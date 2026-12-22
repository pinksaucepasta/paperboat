package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
	"github.com/spf13/cobra"
)

// addLinkFlags are the settings a preview and a tunnel share, in one order and with one wording: who can open it (without
// a choice the workspace's default applies), how long, custom domains and the Host the app sees.
func addLinkFlags(command *cobra.Command) {
	command.Flags().SortFlags = false
	command.Flags().Bool("public", false, "let anyone with the link open it (on Free, browser visitors sign in)")
	command.Flags().Bool("private", false, "only you can open it")
	command.Flags().Bool("team", false, "teammates you grant access can open it")
	addViewerAllowFlag(command)
	command.MarkFlagsMutuallyExclusive("public", "private", "team")
	command.MarkFlagsMutuallyExclusive("public", viewerAllowFlag)
	command.MarkFlagsMutuallyExclusive("team", viewerAllowFlag)
	command.Flags().Duration("ttl", 0, "how long the link stays up, such as 30m or 24h; without it, until you stop or delete it")
	command.Flags().StringSlice("domain", nil, "serve it at this verified custom domain too (repeatable)")
	command.Flags().String("host-header", "", "send this Host to the app instead of the public host (http, https, h2c targets; for dev servers with a host allow-list)")
}

// hostHeaderFlag is the checked --host-header for a target of this scheme, or "".
func hostHeaderFlag(command *cobra.Command, scheme string) (string, error) {
	host, err := command.Flags().GetString("host-header")
	if err != nil {
		return "", err
	}
	host = strings.TrimSpace(host)
	// A pasted URL names its host: https://app.example.test/ is app.example.test.
	for _, prefix := range []string{"http://", "https://"} {
		if len(host) > len(prefix) && strings.EqualFold(host[:len(prefix)], prefix) {
			host = strings.TrimSuffix(host[len(prefix):], "/")
		}
	}
	if host == "" {
		return "", nil
	}
	if !connectorprotocol.ValidOriginHostName(host) {
		return "", previewInvalid(ErrPreviewInvalidTarget, "--host-header must be a bare host name (no port)")
	}
	if scheme != "http" && scheme != "https" && scheme != "h2c" {
		return "", previewInvalid(ErrPreviewInvalidTarget, "--host-header is for http, https and h2c targets")
	}
	return strings.ToLower(host), nil
}

// chosenAccess is the access mode the flags name, or "" to take the workspace's default. --allow starts from a private
// link: until the list is saved, only the owner can open it.
func chosenAccess(command *cobra.Command, allowed []string) string {
	if len(allowed) > 0 {
		return "private"
	}
	for _, mode := range shareAccessModes {
		if on, _ := command.Flags().GetBool(mode); on {
			return mode
		}
	}
	return ""
}

// whoCanOpenLine says who can open a link that has just been made.
func whoCanOpenLine(kind, id, mode, effective string) string {
	who := "anyone with the link"
	switch {
	case effective == tunnelv1.EffectiveAccessSignInFree:
		who = "you, and people you add with `pb " + kind + " access " + id + " --allow EMAIL`"
	case mode == "private":
		who = "only you"
	case mode == "team":
		who = "teammates you grant access"
	}
	return "Who can open it: " + who
}

// linkAccess is who can open one preview or tunnel, as `pb preview access` and `pb tunnel access` print it.
type linkAccess struct {
	Kind       string   `json:"kind"`
	ID         string   `json:"id"`
	AccessMode string   `json:"access_mode"`
	SignIn     bool     `json:"browser_sign_in_required"` // a public link on Free
	RouteID    string   `json:"route_id,omitempty"`
	People     []string `json:"people"`
	policy     api.ViewerPolicy
}

func (a linkAccess) limited() bool {
	return a.policy.Configured && a.policy.Audience != api.ViewerAudiencePublic
}

func (a linkAccess) text() string {
	people := strings.Join(append([]string{"you"}, a.People...), ", ")
	switch {
	case a.AccessMode == "team":
		return "Who can open it: teammates you grant access"
	case a.AccessMode == "private" && len(a.People) == 0:
		return "Who can open it: only you"
	case a.AccessMode == "private":
		return "Who can open it: " + people + ", after signing in"
	case len(a.People) > 0 || a.limited() && !a.SignIn:
		return "Who can open it in a browser: " + people + ", after signing in. The link is public: APIs and webhooks pass without signing in."
	case a.SignIn:
		return "Who can open it in a browser: you, after signing in, and people you add with --allow. APIs and webhooks pass without signing in."
	}
	return "Who can open it: anyone with the link"
}

func linkAccessCommand(kind string) *cobra.Command {
	command := &cobra.Command{Use: "access <" + kind + "> [public|private|team]", Short: "Show or change who can open this " + kind,
		Args: commandArgs(linkAccessArgs), SilenceUsage: true, SilenceErrors: true, RunE: func(command *cobra.Command, args []string) error {
			add, err := accessListFlag(command, viewerAllowFlag)
			if err != nil {
				return err
			}
			remove, err := accessListFlag(command, "remove")
			if err != nil {
				return err
			}
			route, _ := command.Flags().GetString("route")
			mode := ""
			if len(args) == 2 {
				mode = args[1]
			}
			if mode == "team" && len(add)+len(remove) > 0 {
				return localArgumentError("a team link takes grants, not emails: leave --allow and --remove out")
			}
			access, err := readLinkAccess(command, kind, args[0], route)
			if err != nil {
				return err
			}
			if mode != "" && mode != access.AccessMode {
				if access, err = changeLinkMode(command, access, mode); err != nil {
					return err
				}
			}
			if mode == "public" && len(add)+len(remove) == 0 && access.limited() && !access.SignIn {
				if access, err = openToEveryone(command, access); err != nil {
					return err
				}
			}
			if len(add)+len(remove) > 0 {
				if access, err = changeLinkPeople(command, access, add, remove); err != nil {
					return err
				}
			}
			return tunnelOutput(command, access, access.text())
		}}
	command.Flags().StringSlice(viewerAllowFlag, nil, "also let these people in, after signing in: email addresses or *@domain (comma-separated or repeatable)")
	command.Flags().StringSlice("remove", nil, "take these people off the list (comma-separated or repeatable)")
	if kind == "tunnel" {
		command.Flags().String("route", "", "route ID or name whose people to change (needed when the tunnel has several HTTP routes)")
	}
	command.Flags().Bool("json", false, "print who can open it as JSON")
	return command
}

func linkAccessArgs(_ *cobra.Command, args []string) error {
	if len(args) == 0 {
		return errors.New("no link named") // commandArgs names it, with an example
	}
	if len(args) > 2 {
		return localArgumentError("name one link, and optionally public, private or team")
	}
	if len(args) == 2 && !slices.Contains(shareAccessModes, args[1]) {
		return localArgumentError("who can open it is public, private or team")
	}
	return nil
}

// accessListFlag is a checked list of emails and *@domain entries.
func accessListFlag(command *cobra.Command, name string) ([]string, error) {
	values, err := command.Flags().GetStringSlice(name)
	if err != nil || !command.Flags().Changed(name) {
		return nil, err
	}
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}
	list, err := viewerallow.Canonical(values)
	if err != nil {
		return nil, localArgumentError("--" + name + ": " + strings.TrimPrefix(err.Error(), viewerallow.ErrInvalid.Error()+": "))
	}
	return list, nil
}

// readLinkAccess finds the link, its browser route and the people on that route's list. A tunnel with several HTTP
// routes has a list per route, so one must be named before its people are shown or changed.
func readLinkAccess(command *cobra.Command, kind, selector, routeSelector string) (linkAccess, error) {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return linkAccess{}, err
	}
	ctx := command.Context()
	out := linkAccess{Kind: kind, People: []string{}}
	if kind == "preview" {
		lease, err := client.GetPreviewLease(ctx, selector)
		if err != nil {
			return out, err
		}
		out.ID, out.AccessMode, out.RouteID = lease.ID, lease.AccessMode, lease.RouteID
		out.SignIn = lease.EffectiveAccess == tunnelv1.EffectiveAccessSignInFree
		if lease.Target.Scheme == "tcp" {
			out.RouteID = ""
		}
	} else {
		id, err := tunnelDependenciesOf(ctx).resolve(ctx, client, selector)
		if err != nil {
			return out, err
		}
		tunnel, err := retryTunnelRead(ctx, func() (api.Tunnel, error) { return client.GetTunnelV1(ctx, id) })
		if err != nil {
			return out, err
		}
		out.ID, out.AccessMode = tunnel.ID, tunnel.AccessMode
		out.SignIn = tunnel.EffectiveAccess == tunnelv1.EffectiveAccessSignInFree
		if out.RouteID, err = browserRoute(ctx, client, id, routeSelector); err != nil {
			return out, err
		}
	}
	return out, out.readPeople(ctx, client)
}

// browserRoute is the HTTP route whose people are meant: the named one, or the only one. "" is a tunnel with none, or
// with several and none named.
func browserRoute(ctx context.Context, client *api.Client, tunnel, selector string) (string, error) {
	if selector != "" {
		route, err := resolveTunnelRoute(ctx, client, tunnel, selector)
		if err == nil && route.Protocol != "http" {
			err = localArgumentError("only an HTTP route has a list of people")
		}
		return route.ID, err
	}
	page, err := retryTunnelRead(ctx, func() (api.TunnelRoutePage, error) {
		return client.ListTunnelRoutesV1(ctx, tunnel, "", 200)
	})
	if err != nil {
		return "", err
	}
	found := ""
	for _, route := range page.Items {
		if route.Protocol != "http" {
			continue
		}
		if found != "" {
			return "", nil
		}
		found = route.ID
	}
	return found, nil
}

func (a *linkAccess) readPeople(ctx context.Context, client *api.Client) error {
	if a.RouteID == "" || a.AccessMode == "team" {
		return nil
	}
	policy, err := client.GetViewerPolicy(ctx, a.Kind, a.ID, a.RouteID)
	if err != nil {
		return err
	}
	a.setPolicy(policy)
	return nil
}

func (a *linkAccess) setPolicy(policy api.ViewerPolicy) {
	a.policy, a.People = policy, []string{}
	switch {
	case !policy.Configured:
	case policy.Audience == api.ViewerAudienceSpecificEmails:
		a.People = policy.AllowedEmails
	case policy.Audience == api.ViewerAudienceEmailDomain:
		a.People = []string{"*@" + policy.EmailDomain}
	}
}

// changeLinkMode changes the access mode in place: the address stays, and people a stricter mode shuts out are signed
// out at once.
func changeLinkMode(command *cobra.Command, access linkAccess, mode string) (linkAccess, error) {
	if access.Kind == "tunnel" {
		if _, err := patchTunnel(command, access.ID, api.TunnelPatchInput{AccessMode: &mode}); err != nil {
			return access, err
		}
	} else {
		client, err := tunnelDependenciesOf(command.Context()).client(command)
		if err != nil {
			return access, err
		}
		if _, err := client.SetPreviewAccess(command.Context(), access.ID, mode); err != nil {
			return access, err
		}
	}
	return readLinkAccess(command, access.Kind, access.ID, access.RouteID)
}

// openToEveryone takes the list off a public link, so anyone with it can open it in a browser again.
func openToEveryone(command *cobra.Command, access linkAccess) (linkAccess, error) {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return access, err
	}
	saved, err := client.SetViewerPolicy(command.Context(), access.Kind, access.ID, access.RouteID, api.ViewerPolicyInput{Audience: api.ViewerAudiencePublic, ExpectedGeneration: access.policy.Generation})
	if err == nil {
		access.setPolicy(saved)
	}
	return access, err
}

// changeLinkPeople adds and removes people on the route's list, on top of what is saved now.
func changeLinkPeople(command *cobra.Command, access linkAccess, add, remove []string) (linkAccess, error) {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return access, err
	}
	if access.RouteID == "" {
		if access.Kind == "tunnel" {
			return access, localArgumentError("name one HTTP route with --route: each has its own people (`pb tunnel route list " + access.ID + "`)")
		}
		return access, localArgumentError("only an HTTP preview that is still open has a list of people")
	}
	for attempt := 0; ; attempt++ {
		input, err := access.withPeople(add, remove)
		if err != nil {
			return access, err
		}
		saved, err := client.SetViewerPolicy(command.Context(), access.Kind, access.ID, access.RouteID, input)
		if err == nil {
			access.setPolicy(saved)
			return access, nil
		}
		var refusal *api.APIError
		if attempt == 2 || !errors.As(err, &refusal) || refusal.Code != "viewer_policy_conflict" {
			return access, err
		}
		if err := access.readPeople(command.Context(), client); err != nil { // someone else saved meanwhile
			return access, err
		}
	}
}

// withPeople is the policy that saves the changed list. Taking the last person off never opens a link to everyone.
func (a linkAccess) withPeople(add, remove []string) (api.ViewerPolicyInput, error) {
	private := "`pb " + a.Kind + " access " + a.ID + " private"
	switch {
	case a.AccessMode == "team":
		return api.ViewerPolicyInput{}, localArgumentError("teammates you grant access open this link; for a list of emails make it private first: " + private + "`")
	}
	people := slices.Clone(a.People)
	for _, entry := range remove {
		index := slices.Index(people, entry)
		if index < 0 {
			return api.ViewerPolicyInput{}, localArgumentError(entry + " is not on the list")
		}
		people = slices.Delete(people, index, index+1)
	}
	for _, entry := range add {
		if !slices.Contains(people, entry) {
			people = append(people, entry)
		}
	}
	if len(people) > viewerallow.MaxEntries {
		return api.ViewerPolicyInput{}, localArgumentError("a list holds at most 100 entries")
	}
	input := api.ViewerPolicyInput{Audience: api.ViewerAudienceSpecificEmails, AllowedEmails: people, ExpectedGeneration: a.policy.Generation}
	if len(people) == 0 {
		if a.AccessMode == "public" && !a.SignIn {
			return api.ViewerPolicyInput{}, localArgumentError("this is the last person on the list; name who can open it instead: " + private + "` or `pb " + a.Kind + " access " + a.ID + " public`")
		}
		input.Audience, input.AllowedEmails = api.ViewerAudienceOwner, nil
	}
	return input, nil
}
