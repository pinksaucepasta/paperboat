package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/spf13/cobra"
)

// How long a link lives, besides a duration.
const (
	lifetimeStopped = ""       // until it is stopped
	lifetimeWindow  = "window" // while its live view is open in this terminal
)

// shareOptions are the answers of the one options screen.
type shareOptions struct {
	target   string
	access   string // public, private or team; empty takes the workspace's default
	lifetime string
	name     string // set for a permanent address
}

func (o shareOptions) args() []string {
	var args []string
	if o.name != "" {
		origin := o.target
		if parsed, err := parsePreviewTarget(origin); err == nil {
			origin = formatPreviewTarget(parsed)
		}
		args = []string{"tunnel", "create", o.name, "--from", origin}
	} else {
		args = []string{"preview", o.target}
		if o.lifetime != lifetimeWindow {
			args = append(args, "--background")
		}
		if o.lifetime != lifetimeWindow && o.lifetime != lifetimeStopped {
			args = append(args, "--ttl", o.lifetime)
		}
	}
	if o.access != "" {
		args = append(args, "--"+o.access)
	}
	return args
}

var shareAccessModes = []string{"public", "private", "team"}
var shareLifetimes = []string{lifetimeStopped, "30m", "1h", "8h", "24h", lifetimeWindow}

func lifetimeLabel(value string) string {
	switch value {
	case lifetimeStopped:
		return "Until you stop it"
	case lifetimeWindow:
		return "While its live view is open here"
	}
	return "For " + value
}

func nextValue(values []string, current string, delta int) string {
	index := max(0, slices.Index(values, current))
	return values[(index+delta+len(values))%len(values)]
}

// shareForm is the options screen: every choice is a row changed in place, and Enter on the first row does it.
type shareForm struct {
	options  shareOptions
	submit   selector.Item
	defaults policy.DefaultAccess // shown until the person chooses
	tunnel   bool                 // editing a permanent link: it always has a name and no lifetime
	change   bool                 // editing a preview: who can open it and making it permanent change it in place
	fixed    bool                 // editing a preview that this computer cannot make a new link for, so its lifetime stays
	file     bool                 // editing a shared file, which cannot be made permanent
	suggest  string               // the name offered when the link has none
}

// access is what the link gets: the person's choice, else the workspace's default for this kind of link.
func (f *shareForm) access() string {
	if f.options.access != "" {
		return f.options.access
	}
	if f.options.name != "" {
		return f.defaults.Tunnels
	}
	return f.defaults.Previews
}

func (f *shareForm) items() []selector.Item {
	name, lifetime := "No · the address changes with every share", selector.Item{ID: "lifetime", Title: "How long", Description: lifetimeLabel(f.options.lifetime), Cycles: true}
	if f.change {
		name = "No · a name keeps this address for good"
	}
	if f.options.name != "" {
		name, lifetime = f.options.name, selector.Item{ID: "always", Title: "How long", Description: "Always, also after a restart"}
	}
	access := firstNonEmpty(accessLabel(f.access()), "Your workspace's default")
	if f.access() == "public" {
		access += " (on Free: you and people you add; HTTPS ends at the Paperboat edge)"
	}
	if f.change {
		f.submit.Description = "The link stays the same"
		if f.options.name != "" {
			f.submit.Description = "The link stays the same and has no time limit"
		} else if f.options.lifetime != lifetimeStopped {
			f.submit.Description = "Makes a new link; this one stops"
		}
	}
	items := []selector.Item{f.submit, {ID: "access", Title: "Who can open it", Description: access, Cycles: true}}
	if f.tunnel {
		return append(items, selector.Item{ID: "name", Title: "Name", Description: name})
	}
	if !f.fixed || f.options.name != "" {
		items = append(items, lifetime)
	}
	if f.file {
		return items
	}
	return append(items, selector.Item{ID: "name", Title: "Permanent address", Description: name})
}

func (f *shareForm) cycle(id string, delta int) []selector.Item {
	switch id {
	case "access":
		f.options.access = nextValue(shareAccessModes, f.access(), delta)
	case "lifetime":
		f.options.lifetime = nextValue(shareLifetimes, f.options.lifetime, delta)
	}
	return f.items()
}

// typed takes a duration of the person's own, such as 45m.
func (f *shareForm) typed(value string) []selector.Item {
	duration, err := time.ParseDuration(strings.TrimSpace(value))
	if err != nil || duration <= 0 || duration > previewMaximumTTL || f.options.name != "" || f.fixed {
		return nil
	}
	return []selector.Item{{ID: "for:" + strings.TrimSpace(value), Title: "Stop after " + strings.TrimSpace(value), Action: true}}
}

// ask shows the form until its first row is chosen.
func (f *shareForm) ask(command *cobra.Command, title string) error {
	subtitle := "Change a row with the arrow keys; type a time such as 45m for your own."
	if f.tunnel || f.fixed {
		subtitle = "Change a row with the arrow keys."
	}
	selected := f.submit.ID
	for {
		selection, err := homeDependenciesOf(command.Context()).menu(selector.Options{
			Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr(), Title: title, Subtitle: subtitle,
			Items: f.items(), Selected: selected, Cycle: f.cycle, Typed: f.typed,
		})
		if err != nil {
			return err
		}
		selected = selection.Item.ID
		switch {
		case selected == f.submit.ID:
			return nil
		case selected == "name":
			if err := f.askName(command); err != nil && !interactiveCanceled(err) {
				return err
			}
		case strings.HasPrefix(selected, "for:"):
			f.options.lifetime, selected = strings.TrimPrefix(selected, "for:"), f.submit.ID
		}
	}
}

const permanentNameTitle = "Name of the permanent address"

func (f *shareForm) askName(command *cobra.Command) error {
	description := "The link keeps working after a restart. Leave it empty for a temporary link."
	if f.tunnel {
		description = "A label: the address stays the same."
	}
	name, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: permanentNameTitle, Description: description, Placeholder: "my-app", Initial: firstNonEmpty(f.options.name, f.suggest), Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
		if value == "" && !f.tunnel {
			return nil
		}
		return validateTunnelCreateName(value)
	}})
	if err != nil {
		return err
	}
	f.options.name = name
	return nil
}

func shareWithOptions(command *cobra.Command, target string, defaults policy.DefaultAccess) error {
	parsed, err := parsePreviewTarget(target)
	if err != nil {
		return err
	}
	form := &shareForm{options: shareOptions{target: target}, defaults: defaults, submit: selector.Item{ID: "submit", Title: "Share", Description: "Make the link and copy it", Action: true}}
	if err := form.ask(command, "Share "+targetLabel(parsed)); err != nil {
		return err
	}
	return makeLink(command, form.options)
}

// linkMenu is one link: copy it first, everything else below.
func linkMenu(command *cobra.Command, link shareLink) error {
	for {
		selection, err := homeDependenciesOf(command.Context()).menu(selector.Options{
			Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr(), Title: firstNonEmpty(link.url, link.name),
			Subtitle: facts("Who can open it: "+link.who(), link.name, link.target, link.lifetime(), link.stateLabel()), Items: linkItems(link),
		})
		if err != nil {
			return err
		}
		next, done, err := runLinkAction(command, link, selection.Item.ID)
		if err == nil && done {
			return nil
		}
		link = next
		if errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func linkItems(link shareLink) []selector.Item {
	items := []selector.Item{{ID: "copy", Title: "Copy link"}, {ID: "open", Title: "Open in browser"}}
	if link.url != "" && !strings.HasPrefix(link.url, "https://") {
		items = []selector.Item{{ID: "copy", Title: "Copy address"}} // host:port of a TCP or UDP tunnel
	}
	if link.url == "" {
		items = nil // a tunnel on the workspace's own relay has no address until a domain is attached
	}
	if link.kind == "preview" {
		change := selector.Item{ID: "change", Title: "Change", Description: "Who can open it"}
		if link.here && !isSharedFile(link.target) { // a new lifetime is a new link, which only the computer with the app can make
			change.Description += ", how long"
		}
		items = append(items, change)
		if !isSharedFile(link.target) {
			items[len(items)-1].Description += ", permanent address"
			items = append(items, selector.Item{ID: "permanent", Title: "Make permanent", Description: "The same link without a time limit"})
		}
		return append(items,
			selector.Item{ID: "details", Title: "Details", Description: "Address, target and expiry"},
			selector.Item{ID: "stop", Title: "Stop sharing", Description: "The link stops working"},
		)
	}
	items = append(items, selector.Item{ID: "change", Title: "Change", Description: "Who can open it, name"})
	return append(items, tunnelHomeActions(link.state == "paused")...)
}

// runLinkAction does one action and returns the link as it is afterwards, and whether it is gone.
func runLinkAction(command *cobra.Command, link shareLink, action string) (shareLink, bool, error) {
	switch action {
	case "copy":
		copyLink(command, link.url)
		return link, false, nil
	case "open":
		err := hostDependenciesOf(command.Context()).openBrowser(link.url)
		if err == nil {
			selector.SetNotice("Opened in your browser.")
		}
		return link, false, err
	case "change":
		changed, err := changeLink(command, link)
		return changed, false, err
	case "permanent":
		changed, err := makeLinkPermanent(command, link)
		return changed, false, err
	case "details":
		return link, false, runHomeResult(command, []string{"preview", "status", link.id})
	case "stop":
		if err := confirmHomeAction(command, "Stop sharing?", link.url+" stops working for everyone."); err != nil {
			return link, false, err
		}
		return link, true, runHomeResult(command, []string{"preview", "stop", link.id})
	case "status":
		return link, false, runHomeResults(command, "Tunnel "+link.name, []string{"tunnel", "show", link.id}, []string{"tunnel", "status", link.id})
	case "route", "domain":
		client, err := tunnelDependenciesOf(command.Context()).client(command)
		if err != nil {
			return link, false, err
		}
		return link, false, actionHomeTunnelInventory(command, client, link.id, action)
	case "delete": // the CLI asks, naming the tunnel and what is removed
		return link, true, runConfirmingHomeResult(command, []string{"tunnel", "delete", link.id, "--wait"})
	case "pause", "resume":
		if err := confirmHomeAction(command, strings.ToUpper(action[:1])+action[1:]+" "+link.name+"?", tunnelToggleItem(action == "resume").Description); err != nil {
			return link, false, err
		}
		err := runHomeResult(command, []string{"tunnel", action, link.id, "--wait"})
		if err == nil {
			link.state = map[string]string{"pause": "paused", "resume": "active"}[action]
		}
		return link, false, err
	}
	return link, false, runHomeResult(command, []string{"tunnel", action, link.id})
}

func confirmHomeAction(command *cobra.Command, title, description string) error {
	yes, err := homeDependenciesOf(command.Context()).confirm(prompt.ConfirmOptions{Title: title, Description: description, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()})
	if err == nil && !yes {
		return prompt.ErrCanceled
	}
	return err
}

// makeLinkPermanent asks for the name, with the first label of the address ready, and makes the preview a tunnel.
func makeLinkPermanent(command *cobra.Command, link shareLink) (shareLink, error) {
	name, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: permanentNameTitle, Description: "The link stays the same, keeps working after a restart and has no time limit.", Placeholder: "my-app", Initial: permanentName(link.url), Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: validateTunnelCreateName})
	if err != nil {
		return link, err
	}
	return savePermanentLink(command, link, link.access, name)
}

// savePermanentLink changes who can open the preview when that was chosen too, then makes it permanent in place.
func savePermanentLink(command *cobra.Command, link shareLink, access, name string) (shareLink, error) {
	err := homeLoading(command, "Change "+link.url, "Saving", func(ctx context.Context) error {
		if access != link.access {
			client, err := tunnelDependenciesOf(ctx).client(command)
			if err != nil {
				return err
			}
			lease, err := client.SetPreviewAccess(ctx, link.id, access)
			if err != nil {
				return err
			}
			link.access, link.effective = lease.AccessMode, lease.EffectiveAccess
		}
		out, err := makePreviewPermanent(ctx, command, link.id, name)
		if err == nil {
			target, here := link.target, link.here
			link = tunnelShareLink(out.Tunnel)
			link.target, link.here = target, here
			selector.SetNotice("Permanent now, as tunnel " + link.name + ". The link stays the same.")
		}
		return err
	})
	return link, err
}

// changeLink edits a link on the options screen. Who can open it and a permanent address change it in place. A
// preview's lifetime is fixed when it is made, so changing that replaces it: the new link first, then the old one stops.
func changeLink(command *cobra.Command, link shareLink) (shareLink, error) {
	form := &shareForm{tunnel: link.kind == "tunnel", change: link.kind == "preview", fixed: link.kind == "preview" && (!link.here || isSharedFile(link.target)), file: isSharedFile(link.target), suggest: permanentName(link.url), options: shareOptions{target: link.target, access: link.access, name: link.name}, submit: selector.Item{ID: "submit", Title: "Save", Description: "The link stays the same", Action: true}}
	before := form.options
	if err := form.ask(command, "Change "+firstNonEmpty(link.name, link.url)); err != nil {
		return link, err
	}
	if form.options == before {
		return link, nil
	}
	if form.tunnel {
		patch := api.TunnelPatchInput{Name: &form.options.name, AccessMode: &form.options.access}
		err := homeLoading(command, "Change "+link.name, "Saving", func(ctx context.Context) error {
			background := *command
			background.SetContext(ctx)
			out, err := patchTunnel(&background, link.id, patch)
			if err == nil {
				link.name, link.access, link.effective = out.Tunnel.Name, out.Tunnel.AccessMode, out.Tunnel.EffectiveAccess
			}
			return err
		})
		return link, err
	}
	if form.options.name != "" {
		return savePermanentLink(command, link, form.options.access, form.options.name)
	}
	if form.options.lifetime == before.lifetime {
		err := homeLoading(command, "Change "+link.url, "Saving", func(ctx context.Context) error {
			client, err := tunnelDependenciesOf(ctx).client(command)
			if err != nil {
				return err
			}
			lease, err := client.SetPreviewAccess(ctx, link.id, form.options.access)
			if err == nil {
				link.access, link.effective = lease.AccessMode, lease.EffectiveAccess
			}
			return err
		})
		return link, err
	}
	if form.options.lifetime == lifetimeWindow {
		if err := runHomeResult(command, []string{"preview", "stop", link.id}); err != nil {
			return link, err
		}
		return link, makeLink(command, form.options)
	}
	created, err := createShareLink(command, form.options)
	if err != nil {
		return link, err
	}
	stopErr := runHomeResult(command, []string{"preview", "stop", link.id})
	copyLink(command, created.url)
	return created, stopErr
}
