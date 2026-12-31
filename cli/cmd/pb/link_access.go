package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
	"github.com/spf13/cobra"
)

// addLinkFlags are the settings every link has, in one order and with one wording: who can open it (without
// a choice the workspace's default applies), how long, custom domains and the Host the app sees.
func addLinkFlags(command *cobra.Command) {
	command.Flags().SortFlags = false
	addAudienceFlags(command)
	command.Flags().Duration("ttl", 0, "how long the link stays up, such as 30m or 24h; without it, until you stop or delete it")
	command.Flags().StringSlice("domain", nil, "serve it at this verified custom domain too (repeatable)")
	command.Flags().String("host-header", "", "send this Host to the app instead of the public host (http, https, h2c targets; for dev servers with a host allow-list)")
}

// addAudienceFlags are the choices of who can open a link.
func addAudienceFlags(command *cobra.Command) {
	command.Flags().Bool("public", false, "let anyone with the link open it (on Free, only you and the people you add)")
	command.Flags().Bool("private", false, "only you can open it")
	command.Flags().Bool("team", false, "teammates you grant access can open it")
	addViewerAllowFlag(command)
	command.MarkFlagsMutuallyExclusive("public", "private", "team")
	command.MarkFlagsMutuallyExclusive("public", viewerAllowFlag)
	command.MarkFlagsMutuallyExclusive("team", viewerAllowFlag)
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
	if problem := tunnelFlagProblem(tunnelrouterules.NewTunnel{Scheme: scheme, HostHeader: host}); problem != "" {
		return "", temporaryInvalid(ErrTemporaryInvalidTarget, problem)
	}
	return strings.ToLower(host), nil
}

// tunnelFlagProblem names the flag a tunnel of this kind cannot have, and why; empty when there is none.
func tunnelFlagProblem(t tunnelrouterules.NewTunnel) string {
	choice, why := t.Problem()
	switch choice {
	case "":
		return ""
	case "access":
		choice = t.Access
	}
	return "--" + strings.ReplaceAll(choice, "_", "-") + ": " + why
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

// openToRules is who can open a private tunnel that a team governs and that has no list of its own.
const openToRules = "its owner, and whoever an access rule allows"

// whoCanOpenLine says who can open a link that has just been made.
func whoCanOpenLine(id, mode, effective string, rules bool) string {
	who := "anyone with the link"
	switch {
	case rules:
		who = openToRules
	case effective == tunnelv1.EffectiveAccessSignInFree:
		who = "only you. Add people with `pb tunnel access " + id + " --allow EMAIL`"
	case mode == "private":
		who = "only you"
	case mode == "team":
		who = "teammates you grant access"
	}
	return "Who can open it: " + who
}

// linkAccess is who can open one tunnel, as `pb tunnel access` prints it.
type linkAccess struct {
	ID         string   `json:"id"`
	AccessMode string   `json:"access_mode"`
	SignIn     bool     `json:"browser_sign_in_required"` // a public link on Free
	People     []string `json:"people"`
	Rules      bool     `json:"open_to_access_rules,omitempty"` // private, and a team's access rules let others in too
	policy     api.ViewerPolicy
	refused    error // the server shows its list to a person only, not to an API token
	others     int   // how many its list lets in
	web        bool  // only a tunnel that serves HTTP has a list of people
}

func (a linkAccess) limited() bool {
	return a.policy.Configured && a.policy.Audience != api.ViewerAudiencePublic
}

func (a linkAccess) text() string {
	who := "only you"
	if len(a.People) > 0 {
		who = strings.Join(append([]string{"you"}, a.People...), ", ") + ", after signing in"
	} else if a.others > 0 {
		who = fmt.Sprintf("you and the %d on its list, which an API token cannot see", a.others)
	}
	switch {
	case a.AccessMode == "team":
		return "Who can open it: teammates you grant access"
	case a.Rules:
		return "Who can open it: " + openToRules
	case a.AccessMode == "private" || len(a.People) > 0 || a.others > 0 || a.limited() || a.SignIn:
		return "Who can open it: " + who
	}
	return "Who can open it: anyone with the link"
}

func linkAccessCommand() *cobra.Command {
	command := &cobra.Command{Use: "access <tunnel> [public|private|team]", Short: "Show or change who can open this tunnel",
		Args: commandArgs(linkAccessArgs), SilenceUsage: true, SilenceErrors: true, RunE: func(command *cobra.Command, args []string) error {
			add, err := accessListFlag(command, viewerAllowFlag)
			if err != nil {
				return err
			}
			remove, err := accessListFlag(command, "remove")
			if err != nil {
				return err
			}
			mode := ""
			if len(args) == 2 {
				mode = args[1]
			}
			if mode == "team" && len(add)+len(remove) > 0 {
				return localArgumentError("a team link takes grants, not emails: leave --allow and --remove out")
			}
			if mode == "public" && len(add) > 0 {
				return localArgumentError("anyone can open a public link: leave --allow out, or leave public out to limit it to a list")
			}
			if mode != "" && len(remove) > 0 {
				return localArgumentError("naming who can open it ends the access of everyone on the list: leave --remove out")
			}
			access, err := readLinkAccess(command, args[0])
			if err != nil {
				return err
			}
			if len(add)+len(remove) > 0 && !access.web {
				return localArgumentError("only a web tunnel has a list of people")
			}
			if len(add) > 0 && mode == "private" && access.AccessMode == "team" {
				if err := access.askAsPrivate(command); err != nil {
					return err
				}
			}
			if len(add)+len(remove) > 0 && access.refused != nil {
				return access.refused // before anything changes
			}
			if mode != "" { // also when it has that mode: the server ends its list of people with it
				if access, err = changeLinkMode(command, access, mode); err != nil {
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

// readLinkAccess finds the link and the people on its list.
func readLinkAccess(command *cobra.Command, selector string) (linkAccess, error) {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return linkAccess{}, err
	}
	ctx := command.Context()
	out := linkAccess{People: []string{}}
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
	out.Rules = tunnel.OpenToAccessRules
	if tunnel.AllowedViewers != nil {
		out.others = *tunnel.AllowedViewers
	}
	out.web = slices.Contains(tunnel.Protocols, "http")
	return out, out.readPeople(ctx, client)
}

func (a *linkAccess) readPeople(ctx context.Context, client *api.Client) error {
	if !a.web || a.AccessMode == "team" {
		return nil
	}
	policy, err := client.GetViewerPolicy(ctx, a.ID)
	var refusal *api.APIError
	if errors.As(err, &refusal) && refusal.Code == "viewer_policy_needs_person" {
		a.refused = err
		return nil
	}
	a.others = 0
	if err != nil {
		return err
	}
	a.setPolicy(policy)
	return nil
}

// askAsPrivate asks for the list of a team link, which is read only once the link is private: a refusal comes before it
// closes.
func (a *linkAccess) askAsPrivate(command *cobra.Command) error {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return err
	}
	private := *a
	private.AccessMode = "private"
	err = private.readPeople(command.Context(), client)
	a.refused = private.refused
	return err
}

func (a *linkAccess) setPolicy(policy api.ViewerPolicy) {
	a.policy, a.People = policy, []string{}
	a.Rules = a.Rules && !policy.Configured // a saved list, also an empty one, is all who get in
	switch {
	case !policy.Configured:
	case policy.Audience == api.ViewerAudienceSpecificEmails:
		a.People = policy.AllowedEmails
	case policy.Audience == api.ViewerAudienceEmailDomain:
		a.People = []string{"*@" + policy.EmailDomain}
	}
}

// changeLinkMode changes the access mode in place: the address stays, the list of people ends and they are signed out at
// once.
func changeLinkMode(command *cobra.Command, access linkAccess, mode string) (linkAccess, error) {
	if _, err := patchTunnel(command, access.ID, api.TunnelPatchInput{AccessMode: &mode}); err != nil {
		return access, err
	}
	return readLinkAccess(command, access.ID)
}

// changeLinkPeople adds and removes people on the link's list, on top of what is saved now.
func changeLinkPeople(command *cobra.Command, access linkAccess, add, remove []string) (linkAccess, error) {
	client, err := tunnelDependenciesOf(command.Context()).client(command)
	if err != nil {
		return access, err
	}
	for attempt := 0; ; attempt++ {
		input, err := access.withPeople(add, remove)
		if err != nil {
			return access, err
		}
		saved, err := client.SetViewerPolicy(command.Context(), access.ID, input)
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
	private := "`pb tunnel access " + a.ID + " private"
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
			return api.ViewerPolicyInput{}, localArgumentError("this is the last person on the list; name who can open it instead: " + private + "` or `pb tunnel access " + a.ID + " public`")
		}
		input.Audience, input.AllowedEmails = api.ViewerAudienceOwner, nil
	}
	return input, nil
}
