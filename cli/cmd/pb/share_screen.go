package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

// shareLink is one link to an app: a tunnel, temporary or lasting.
type shareLink struct {
	temporary     bool
	id, name      string // a temporary one has no name
	url           string
	target        string // empty for a lasting one: its routes say where traffic goes
	access, state string
	effective     string     // the server's effective_access: a public link on Free is only its owner's and their people's
	rules         bool       // private, and a team's access rules let others in too
	byPlan        bool       // the workspace's plan paused it
	deadline      *time.Time // when it stops by itself
	here          bool       // the app runs on this computer
}

func temporaryShareLink(lease api.TunnelLease, machineID string) shareLink {
	link := shareLink{temporary: true, id: lease.ID, url: lease.Endpoint, access: lease.AccessMode, effective: lease.EffectiveAccess, rules: lease.OpenToAccessRules, state: lease.State, here: lease.OwnerMachineID == machineID,
		target: formatTemporaryTarget(tunnellease.LeaseTarget{Scheme: lease.Target.Scheme, Address: lease.Target.Address, HostHeader: lease.Target.HostHeader})}
	if lease.UserDeadline != nil && time.Until(*lease.UserDeadline) < temporaryUntilStoppedTTL-24*time.Hour {
		link.deadline = lease.UserDeadline
	}
	return link
}

func shareLinkOf(tunnel api.Tunnel, machineID string) shareLink {
	link := tunnelShareLink(tunnel)
	if lease, err := tunnel.Leased(); err == nil {
		link = temporaryShareLink(lease, machineID)
	}
	link.byPlan = tunnel.PausedByPlan
	if tunnelEnded(tunnel) {
		link.state, link.byPlan = linkEnded, false
	}
	return link
}

// linkEnded is the state of a lasting tunnel past its end: there is nothing left to do with it but look.
const linkEnded = "ended"

func tunnelShareLink(tunnel api.Tunnel) shareLink {
	return shareLink{byPlan: tunnel.PausedByPlan, id: tunnel.ID, name: tunnel.Name, url: tunnel.StableEndpoint, access: tunnel.AccessMode, effective: tunnel.EffectiveAccess, rules: tunnel.OpenToAccessRules, state: tunnel.DesiredState, deadline: tunnel.ExpiresAt}
}

// accessLabel says who can open a link, in the words used on every screen.
func accessLabel(mode string) string {
	switch mode {
	case "private":
		return "Only me"
	case "team":
		return "Teammates you grant access"
	case "public":
		return "Anyone with the link"
	}
	return mode
}

// who says who can open this link; a public one on Free is its owner's, and a team's rules open a private one of it.
func (l shareLink) who() string {
	if l.effective == tunnelv1.EffectiveAccessSignInFree {
		return "Only me"
	}
	if l.rules {
		return strings.ToUpper(openToRules[:1]) + openToRules[1:]
	}
	return accessLabel(l.access)
}

func (l shareLink) port() string {
	parsed, err := url.Parse(l.target)
	if err != nil {
		return ""
	}
	return parsed.Port()
}

// ended reports whether a link of either kind is past its end and can only be viewed.
func (l shareLink) ended() bool {
	return l.state == linkEnded || l.temporary && (l.state == "expired" || l.state == "stopped" || l.state == "owner_disconnected")
}

func (l shareLink) lifetime() string {
	switch {
	case l.ended():
		return ""
	case l.deadline != nil:
		return "stops " + relativeTime(l.deadline)
	case !l.temporary:
		return "permanent"
	}
	return "until you stop it"
}

func (l shareLink) stateLabel() string {
	if l.ended() {
		if l.state == linkEnded {
			return linkEnded
		}
		return strings.ReplaceAll(l.state, "_", " ")
	}
	if l.byPlan {
		return pausedByPlan
	}
	switch l.state {
	case "ready", "active":
		return ""
	case "origin_unavailable":
		return "app not responding"
	}
	return strings.ReplaceAll(l.state, "_", " ")
}

// facts are the parts that are known, separated the same way everywhere.
func facts(values ...string) string {
	return strings.Join(slices.DeleteFunc(values, func(value string) bool { return value == "" }), " · ")
}

func (l shareLink) item() selector.Item {
	title, where := firstNonEmpty(strings.TrimPrefix(l.url, "https://"), l.id), l.target
	if l.name != "" {
		title = l.name
	}
	if port := l.port(); port != "" {
		where = "port " + port
	}
	return selector.Item{ID: "link:" + l.id, Group: "Shared links", Title: title, Description: facts(l.stateLabel(), where, l.who(), l.lifetime()), Search: "link " + l.url + " " + l.access + " " + l.state + " " + l.id}
}

// shareData is what the share screen lists.
type shareData struct {
	services []machineservices.Service
	names    map[uint16]string
	links    []shareLink
	filters  url.Values
	defaults policy.DefaultAccess // who opens a new link when nobody chooses; empty until it is read
	cursor   string               // more links than listed
}

func (d *shareData) loadServices(ctx context.Context) {
	services, err := machineservices.Snapshot(ctx)
	if err != nil {
		return // typing a port still works
	}
	services = slices.DeleteFunc(services, func(s machineservices.Service) bool { return s.UDP }) // a link made here is TCP
	ports := make([]uint16, 0, len(services))
	for _, service := range services {
		ports = append(ports, service.Port)
	}
	d.services, d.names = services, machineservices.ListenerNames(ctx, ports)
}

const shareLinkPage = 100

// loadLinks reads the workspace's tunnels, what is live first: the first page, or the one after what is listed. Ended ones
// are listed only when the filter names that state.
func (d *shareData) loadLinks(ctx context.Context, command *cobra.Command, more bool) error {
	client, err := tunnelDependenciesOf(ctx).client(command)
	if err != nil {
		return err
	}
	var page api.TunnelPage
	var group sync.WaitGroup
	group.Go(func() { page, err = client.ListTunnelsV1(ctx, d.cursor, shareLinkPage, d.filters) })
	if d.defaults == (policy.DefaultAccess{}) {
		group.Go(func() { d.defaults = workspaceDefaultAccess(ctx, client) })
	}
	group.Wait()
	if err != nil {
		return err
	}
	if page.NextCursor != "" && page.NextCursor == d.cursor {
		return errors.New("inventory pagination did not advance")
	}
	links := make([]shareLink, 0, len(page.Items))
	machineID, _ := configuredMachineID()
	for _, tunnel := range page.Items {
		links = append(links, shareLinkOf(tunnel, machineID))
	}
	if more {
		links = append(slices.Clone(d.links), links...)
	}
	d.links, d.cursor = links, page.NextCursor
	return nil
}

// workspaceDefaultAccess is the current workspace's default access, or empty when it cannot be read: the server applies
// it to a link made without a choice either way.
func workspaceDefaultAccess(ctx context.Context, client *api.Client) policy.DefaultAccess {
	page, err := client.ListWorkspaces(ctx)
	if err != nil {
		return policy.DefaultAccess{}
	}
	current := firstNonEmpty(client.Workspace(), "personal")
	for _, item := range page.Items {
		if item.ID == current {
			return item.DefaultAccess
		}
	}
	return policy.DefaultAccess{}
}

// likelyApp ranks ports people develop on before databases and other services.
func likelyApp(port uint16) bool {
	switch port {
	case 3306, 5432, 9000, 9092:
		return false
	}
	return port >= 3000 && port < 10000
}

// ephemeralPorts are handed out by the system to whatever asks; nobody chose them for an app.
const ephemeralPorts = 32768

// nothing reports whether the list would show only the row that asks for a port.
func (d shareData) nothing() bool {
	return len(d.filters) == 0 && !slices.ContainsFunc(d.items(), func(item selector.Item) bool { return !item.Hidden && item.ID != shareOther })
}

func (d *shareData) items() []selector.Item {
	services := slices.Clone(d.services)
	slices.SortStableFunc(services, func(a, b machineservices.Service) int { return compareFavorites(likelyApp(a.Port), likelyApp(b.Port)) })
	shared := map[string]shareLink{}
	for _, link := range d.links {
		if link.here && link.port() != "" {
			shared[link.port()] = link
		}
	}
	var items []selector.Item
	for _, service := range services {
		port := strconv.Itoa(int(service.Port))
		already := ""
		if link, ok := shared[port]; ok {
			already = "shared: " + strings.ToLower(link.who())
		}
		items = append(items, selector.Item{ID: "app:" + port, Group: "Apps on this computer", Title: port, Description: facts(d.names[service.Port], already), Search: "port",
			Hidden: service.OtherUser || service.Port < 1024 || service.Port >= ephemeralPorts})
	}
	items = append(items, selector.Item{ID: shareOther, Group: "Apps on this computer", Title: "Another port or address", Description: "Type it yourself", Search: "enter type custom url socket udp", Action: true})
	for _, link := range d.links {
		items = append(items, link.item())
	}
	if d.cursor != "" {
		items = append(items, selector.Item{ID: "more", Group: "Shared links", Title: "Load more links", Action: true})
	}
	return items
}

// shareOther is the row that asks for a port no app listens on yet.
const shareOther = "other"

// askShareTarget asks for a port, URL or socket path and returns the row that typing it in the list would show.
func askShareTarget(command *cobra.Command) (selector.Item, error) {
	value, err := askText(command, "Share another port", "A port (3000), a URL, a socket path, or udp://127.0.0.1:PORT.", "", func(value string) error {
		if shareTypedRows(value) == nil {
			return errors.New("type a port from 1 to 65535, a URL or a socket path")
		}
		return nil
	})
	if err != nil {
		return selector.Item{}, err
	}
	return shareTypedRows(value)[0], nil
}

func shareTypedRows(value string) []selector.Item {
	value = strings.TrimSpace(value)
	udp := func(target, label string) selector.Item {
		return selector.Item{ID: "udp:" + target, Title: "Share UDP " + label, Description: "Makes a public host name and port; anyone can send to it", Action: true}
	}
	if scheme, address, err := splitTunnelOrigin(value); err == nil && scheme == "udp" {
		return []selector.Item{udp(value, address)}
	}
	target, err := parseTemporaryTarget(value)
	if err != nil {
		return nil
	}
	rows := []selector.Item{{ID: "app:" + value, Title: "Share " + targetLabel(target), Description: "Makes a link and copies it", Action: true}}
	if port, err := strconv.ParseUint(value, 10, 16); err == nil && port != 0 {
		rows = append(rows, udp(fmt.Sprintf("udp://127.0.0.1:%d", port), "port "+value))
	}
	return rows
}

// targetLabel names an app the way a person would: its port when it is a local one.
func targetLabel(target tunnellease.LeaseTarget) string {
	if host, port, err := net.SplitHostPort(target.Address); err == nil && target.Scheme == "http" && host == "127.0.0.1" && target.Path == "" {
		return "port " + port
	}
	return formatTemporaryTarget(target) + target.Path
}

// actionShare is the one screen for links: the apps running here, and every link there is. Enter on an app
// makes a link with the workspace's default access and copies it; Tab asks who, how long and under which name first.
func actionShare(command *cobra.Command) error {
	home, _ := command.Context().Value(homeDataKey{}).(*homeData)
	state := &latest[shareData]{value: shareData{filters: url.Values{}}}
	if known, ok := home.lastRows("share").(shareData); ok {
		state.value = known
	} else if err := homeLoading(command, "Share a port", "Looking for apps on this computer", func(ctx context.Context) error {
		data := state.get()
		data.loadServices(ctx)
		state.set(ctx, data)
		return nil
	}); err != nil {
		return err
	}
	defer func() {
		if data := state.get(); len(data.filters) == 0 {
			home.keepRows("share", data)
		}
	}()
	selected, loaded := "", false
	for {
		if data := state.get(); data.nothing() && !loaded { // links may exist without an app running here
			if err := homeLoading(command, "Share a port", "Loading links", func(ctx context.Context) error {
				err := data.loadLinks(ctx, command, false)
				state.set(ctx, data)
				return err
			}); err != nil {
				return err
			}
		}
		if state.get().nothing() { // a list with one row is no choice: ask at once
			err := runShareSelection(command, state, selector.Result{Item: selector.Item{ID: shareOther}})
			if errors.Is(err, selector.ErrInterrupted) || interactiveCanceled(err) {
				return err
			}
			if err != nil {
				if err := showHomeFailure(command, err); err != nil {
					return err
				}
			}
			loaded = true
			continue
		}
		selection, err := homeDependenciesOf(command.Context()).menu(shareMenu(command, state, selected, !loaded))
		if err != nil {
			return err
		}
		selected, loaded = selection.Item.ID, true
		if err = runShareSelection(command, state, selection); errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func shareMenu(command *cobra.Command, state *latest[shareData], selected string, now bool) selector.Options {
	data := state.get()
	subtitle := "Enter makes a link and copies it; Tab first asks who can open it."
	if len(data.filters) > 0 {
		subtitle = "Links filtered by " + strings.ReplaceAll(data.filters.Encode(), "&", ", ") + ". Ctrl+L changes it."
	}
	return selector.Options{
		Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr(), Title: "Share a port", Subtitle: subtitle,
		Items: data.items(), Selected: selected, Select: "share", Typed: shareTypedRows,
		Refresh: func(ctx context.Context) ([]selector.Item, error) {
			next := shareData{filters: data.filters, defaults: data.defaults}
			next.loadServices(ctx)
			if err := next.loadLinks(ctx, command, false); err != nil {
				return nil, err
			}
			state.set(ctx, next)
			return next.items(), nil
		},
		RefreshNow: now, RefreshEvery: homeServerEvery,
		Keys: []selector.Key{
			{Key: "tab", Action: "options", Desc: "options"},
			{Key: "ctrl+y", Action: "copy", Desc: "copy link", Row: true},
			{Key: "ctrl+l", Action: "filter", Desc: "filter links"},
			{Key: "ctrl+r", Action: "refresh", Desc: "refresh"},
		},
	}
}

func runShareSelection(command *cobra.Command, state *latest[shareData], selection selector.Result) error {
	data := state.get()
	if selection.Item.ID == shareOther && (selection.Action == "" || selection.Action == "options") {
		item, err := askShareTarget(command)
		if err != nil {
			return err
		}
		selection.Item = item
	}
	kind, value, _ := strings.Cut(selection.Item.ID, ":")
	reload := func(more bool) error {
		return homeLoading(command, "Share a port", "Loading links", func(ctx context.Context) error {
			data.loadServices(ctx)
			if err := data.loadLinks(ctx, command, more); err != nil {
				return err
			}
			state.set(ctx, data)
			return nil
		})
	}
	switch {
	case selection.Action == "refresh":
		return reload(false)
	case selection.Action == "filter":
		filters, err := promptInventoryFilters(command, data.filters)
		if err != nil {
			return err
		}
		data.filters, data.cursor = filters, ""
		return reload(false)
	case kind == "more":
		return reload(true)
	case kind == "udp":
		if err := executeInteractiveCommand(command, []string{"tunnel", "create", value}); err != nil {
			return err
		}
		return reload(false)
	case kind == "app" && selection.Action == "options":
		if err := shareWithOptions(command, value, data.defaults); err != nil {
			return err
		}
		return reload(false)
	case kind == "app":
		if index := slices.IndexFunc(data.links, func(link shareLink) bool { return link.here && link.port() == value }); index >= 0 {
			return linkMenu(command, data.links[index]) // one link per app is enough
		}
		if err := shareTarget(command, value); err != nil {
			return err
		}
		return reload(false)
	case kind == "link":
		index := slices.IndexFunc(data.links, func(link shareLink) bool { return link.id == value })
		if index < 0 {
			return nil
		}
		if selection.Action == "copy" {
			if !data.links[index].ended() {
				copyLink(command, data.links[index].url)
			}
			return nil
		}
		if err := linkMenu(command, data.links[index]); err != nil && !interactiveCanceled(err) {
			return err
		}
		return reload(false)
	}
	return nil
}

// shareTarget shares an app without questions: with the workspace's default access, until it is stopped.
func shareTarget(command *cobra.Command, target string) error {
	return makeLink(command, shareOptions{target: target})
}

func makeLink(command *cobra.Command, options shareOptions) error {
	if options.lifetime == lifetimeWindow {
		return executeInteractiveCommand(command, options.args())
	}
	link, err := createShareLink(command, options)
	if err != nil {
		return err
	}
	copyLink(command, link.url)
	return linkMenu(command, link)
}

// createShareLink runs the command a person would type and reads the link from its JSON.
func createShareLink(command *cobra.Command, options shareOptions) (shareLink, error) {
	text, err := runHomeCapture(command, append(options.args(), "--json"))
	if err != nil {
		return shareLink{}, err
	}
	if options.name == "" {
		var lease api.TunnelLease
		if err := json.Unmarshal([]byte(text), &lease); err != nil {
			return shareLink{}, fmt.Errorf("read the new link: %w", err)
		}
		return temporaryShareLink(lease, lease.OwnerMachineID), nil
	}
	var created tunnelCreateOutput
	if err := json.Unmarshal([]byte(text), &created); err != nil {
		return shareLink{}, fmt.Errorf("read the new link: %w", err)
	}
	link := tunnelShareLink(created.Tunnel)
	link.target = options.target
	return link, nil
}

func copyLink(command *cobra.Command, link string) {
	if link != "" {
		copyNamed(command, "Link", link)
	}
}

func copyText(command *cobra.Command, text string) { copyNamed(command, text, text) }

func copyNamed(command *cobra.Command, name, text string) {
	if homeDependenciesOf(command.Context()).copy(command.ErrOrStderr(), text) {
		selector.SetNotice(name + " copied.")
		return
	}
	selector.SetNotice(name + " sent to your terminal's clipboard. If it did not arrive, select it above with Shift+drag.")
}

// runShareScreen opens the share screen for `pb tunnel`.
func runShareScreen(command *cobra.Command) error {
	defer selector.BeginScreen(command.ErrOrStderr())()
	return actionShare(command)
}
