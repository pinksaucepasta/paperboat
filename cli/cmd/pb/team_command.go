package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
	"github.com/spf13/cobra"
)

func teamCobraCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "team",
		Short: "Manage teams, members and permissions",
		Long:  "Manage teams and explicit resource permissions. Owners appoint admins, transfer ownership, delete teams and reset ENV. Admins manage ordinary members and grants; ENV rotation requires authorized keys. Owners must transfer ownership before leaving. Removal ends team access and adopted defaults; independently granted Git access and previously received files or secrets remain. Team deletion revokes team-owned machines and preserves personal resources. Membership alone does not grant machine use, ENV values or tunnels. Mutations use the current team generation to reject stale edits; read pb team get before retrying a conflicting change.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return localArgumentError("unknown team action; run `pb team --help` to list supported actions")
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error { return command.Help() },
	}
	root.AddCommand(
		teamInvitationsCommand(), teamInvitationShowCommand(), teamActivityCommand(), teamReadCommand("list"), teamReadCommand("get"), teamCreateCommand(), teamInviteCommand(),
		teamAcceptCommand(), teamDeclineCommand(), teamCancelInviteCommand(), teamMutationCommand("role"),
		teamMutationCommand("remove"), teamMutationCommand("leave"), teamMutationCommand("transfer"),
		teamMutationCommand("delete"), teamGrantCommand(), teamAttachCommand(), teamMachineCommand(), teamSSOCommand(), teamSCIMCommand(), teamBucketCommand(),
	)
	nameSuspendedTeam(root)
	return root
}

// nameSuspendedTeam makes the leaf commands that take a team as their first argument say which team
// is suspended when the server refuses a change with team_suspended (F12-06).
func nameSuspendedTeam(command *cobra.Command) {
	subcommands := command.Commands()
	for _, sub := range subcommands {
		nameSuspendedTeam(sub)
	}
	if len(subcommands) != 0 || command.RunE == nil || !strings.Contains(command.Use, "<team>") {
		return
	}
	run := command.RunE
	command.RunE = func(c *cobra.Command, args []string) error {
		err := run(c, args)
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && apiErr.Code == "team_suspended" && len(args) > 0 && validTeamCLIIdentifier(args[0]) {
			apiErr.Team = args[0]
		}
		return err
	}
}

func teamReadCommand(action string) *cobra.Command {
	use := "list"
	args := cobra.NoArgs
	if action == "get" {
		use, args = "get <team>", cobra.ExactArgs(1)
	}
	short := "List teams"
	if action == "get" {
		short = "Show one team: members, machines and permissions"
	}
	c := &cobra.Command{Use: use, Short: short, Args: commandArgs(args), RunE: func(c *cobra.Command, values []string) error {
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		jsonOutput, _ := c.Flags().GetBool("json")
		if action == "get" {
			if !validTeamCLIIdentifier(values[0]) {
				return localArgumentError("team must be a valid identifier")
			}
			team, err := client.GetTeamDetails(c.Context(), values[0])
			if err != nil {
				return err
			}
			return writeTeamOutput(c, jsonOutput, team)
		}
		teams, err := client.ListTeams(c.Context())
		if err != nil {
			return err
		}
		sort.Slice(teams, func(i, j int) bool { return teams[i].TeamID < teams[j].TeamID })
		if jsonOutput {
			return json.NewEncoder(c.OutOrStdout()).Encode(teams)
		}
		return writeTeamList(c.OutOrStdout(), teams)
	}}
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

// startPaidTeamCreate reserves the Team and returns the Checkout that pays for
// its seats. The operation ID is derived from the request, so repeating the same
// command after a lost response reuses the same order instead of creating another.
func startPaidTeamCreate(ctx context.Context, client *api.Client, team, name string, seats int, interval string, acceptTerms bool) (api.TeamCheckout, error) {
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return api.TeamCheckout{}, err
	}
	console, err := url.Parse(strings.TrimRight(configuration.ConsoleURL, "/"))
	if err != nil || console.Host == "" || console.Scheme != "https" && console.Scheme != "http" {
		return api.TeamCheckout{}, errors.New("the Paperboat server did not publish its console address; update pb or contact the server operator")
	}
	consent := configuration.PurchaseConsent
	if consent.Version == "" || consent.Text == "" {
		return api.TeamCheckout{}, errors.New("the Paperboat server did not publish its purchase terms; update pb or contact the server operator")
	}
	if !acceptTerms {
		return api.TeamCheckout{}, commandRejection{reason: commandRejectTermsNotAccepted, detail: consent.Text}
	}
	back := console.String() + "/team"
	sum := sha256.Sum256([]byte(fmt.Sprintf("team-create\x00%s\x00%s\x00%d\x00%s", team, name, seats, interval)))
	operation := "operation_" + hex.EncodeToString(sum[:16])
	return client.CreateTeam(ctx, api.TeamCreateRequest{OperationID: operation, TeamID: team, Name: name, Seats: seats, Interval: interval, SuccessURL: back + "?created=" + url.QueryEscape(team), CancelURL: back, TermsVersion: consent.Version})
}

// checkTeamSeats refuses a seat count outside the seat range Billing publishes. When the overview
// cannot be read or carries no seat range, the server decides when the team is created.
func checkTeamSeats(ctx context.Context, client *api.Client, seats int) error {
	overview, err := client.PersonalWorkspaceLimits(ctx)
	if err != nil {
		return nil
	}
	bounds, ok := overview.Limits["seats"]
	if !ok {
		return nil
	}
	if bounds.Min != nil && seats < *bounds.Min {
		return localArgumentError(fmt.Sprintf("--seats must be at least %d; the owner uses one seat", *bounds.Min))
	}
	if bounds.Limit != nil && seats > *bounds.Limit {
		return localArgumentError(fmt.Sprintf("--seats must be at most %d; the owner uses one seat", *bounds.Limit))
	}
	return nil
}

// createTeamWithoutSeats makes the team at once: a server with its own accounts sells nothing.
func createTeamWithoutSeats(c *cobra.Command, client *api.Client, team, name string) error {
	for _, flag := range []string{"seats", "interval", "accept-terms", "no-wait", "wait-timeout"} {
		if c.Flags().Changed(flag) {
			return localArgumentError("--" + flag + " is for a server that sells seats; this one has none to buy")
		}
	}
	sum := sha256.Sum256([]byte("team-create\x00" + team + "\x00" + name))
	if _, err := client.CreateTeam(c.Context(), api.TeamCreateRequest{OperationID: "operation_" + hex.EncodeToString(sum[:16]), TeamID: team, Name: name}); err != nil {
		return teamCreateFailure(err)
	}
	if jsonOutput, _ := c.Flags().GetBool("json"); jsonOutput {
		return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"team_id": team, "state": "active"})
	}
	_, err := fmt.Fprintf(c.OutOrStdout(), "Team %s is ready. Invite people with `pb team invite %s <address>`.\n", team, team)
	return err
}

func teamCreateCommand() *cobra.Command {
	c := &cobra.Command{Use: "create <team>", Short: "Create a team", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(c *cobra.Command, args []string) error {
		if !validTeamCLIIdentifier(args[0]) {
			return localArgumentError("team must be a valid identifier")
		}
		name, _ := c.Flags().GetString("name")
		seats, _ := c.Flags().GetInt("seats")
		interval, _ := c.Flags().GetString("interval")
		if seats < 1 {
			return localArgumentError("--seats must be at least 1; the owner uses one seat")
		}
		if interval != "month" && interval != "year" {
			return localArgumentError("--interval must be month or year")
		}
		acceptTerms, _ := c.Flags().GetBool("accept-terms")
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		if configuration, err := client.ClientConfiguration(c.Context()); err != nil {
			return err
		} else if slices.Contains(configuration.Features, serverfeature.OwnAccounts) {
			return createTeamWithoutSeats(c, client, args[0], name)
		}
		if err := checkTeamSeats(c.Context(), client, seats); err != nil {
			return err
		}
		checkout, err := startPaidTeamCreate(c.Context(), client, args[0], name, seats, interval, acceptTerms)
		if err != nil {
			return teamCreateFailure(err)
		}
		jsonOutput, _ := c.Flags().GetBool("json")
		noWait, _ := c.Flags().GetBool("no-wait")
		if jsonOutput {
			if err := json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"team_id": args[0], "state": "awaiting_payment", "checkout_url": checkout.URL, "seats": seats, "interval": interval}); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(c.OutOrStdout(), "To create team %s, pay for %d seat(s) (billed per %s) here:\n  %s\nThe team is created when payment completes.\n", args[0], seats, interval, checkout.URL)
		}
		if err := openBrowserInteractive(c.Context(), jsonOutput, checkout.URL); err != nil {
			fmt.Fprintln(c.ErrOrStderr(), "Could not open a browser; open the link above.")
		}
		if noWait {
			return nil
		}
		timeout, _ := c.Flags().GetDuration("wait-timeout")
		return waitForPaidTeam(c, client, args[0], timeout, jsonOutput)
	}}
	c.Flags().String("name", "", "the name people see, such as \"Acme Inc\" (default: the team ID)")
	c.Flags().Int("seats", 1, "seats to buy, including the owner's")
	c.Flags().String("interval", "month", "billing interval: month or year")
	c.Flags().Bool("accept-terms", false, "agree to the no-refund terms the command prints; required to pay")
	c.Flags().Bool("no-wait", false, "print the Checkout link and return without waiting for payment")
	c.Flags().Duration("wait-timeout", 15*time.Minute, "how long to wait for payment before returning")
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

// teamSeatFailure turns the server's seat_required code (not its message text)
// into the recovery the inviter can act on.
func teamSeatFailure(err error) error {
	var rejected *api.APIError
	if errors.As(err, &rejected) && rejected.Code == "seat_required" {
		return commandRejection{reason: commandRejectTeamSeatRequired}
	}
	return err
}

// teamCreateFailure explains the stable server codes a creator can act on.
func teamCreateFailure(err error) error {
	var rejected *api.APIError
	if errors.As(err, &rejected) {
		switch rejected.Code {
		case "team_reserved":
			return commandRejection{reason: commandRejectTeamReserved}
		case "validation_failed":
			return commandRejection{reason: commandRejectTeamRequestInvalid}
		}
	}
	return err
}

// waitForPaidTeam polls until the paid Team exists. Waiting is bounded; payment
// is not cancelled when it is interrupted, so the message says how to continue.
func waitForPaidTeam(c *cobra.Command, client *api.Client, team string, timeout time.Duration, jsonOutput bool) error {
	ctx, cancel := context.WithTimeout(c.Context(), timeout)
	defer cancel()
	ticker := time.NewTicker(timingsOf(ctx).teamCreatePoll)
	defer ticker.Stop()
	endWait := func(bool) {}
	if !jsonOutput {
		endWait = hostruntimecmd.StartWaitStep(c.ErrOrStderr(), "Waiting for payment (Ctrl+C stops waiting; the team is still created once you pay)...")
	}
	for {
		found, err := client.GetTeam(ctx, team)
		switch {
		case err == nil:
			endWait(true)
			return writeTeamOutput(c, jsonOutput, found)
		case !api.IsNotFound(err) && ctx.Err() == nil:
			endWait(false)
			return err
		}
		select {
		case <-ctx.Done():
			endWait(false)
			return fmt.Errorf("stopped waiting before team %s was created; after paying, check with `pb team get %s`", team, team)
		case <-ticker.C:
		}
	}
}

func teamInviteCommand() *cobra.Command {
	c := &cobra.Command{Use: "invite <team> <email>", Short: "Invite a member by email, including before signup", Args: commandArgs(cobra.ExactArgs(2)), RunE: func(c *cobra.Command, args []string) error {
		email := strings.TrimSpace(args[1])
		address, emailErr := mail.ParseAddress(email)
		if !validTeamCLIIdentifier(args[0]) || emailErr != nil || address.Address != email {
			return localArgumentError("use an exact team ID and a valid email address")
		}
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		generation, err := currentTeamGeneration(c, client, args[0])
		if err != nil {
			return err
		}
		invite, err := client.InviteTeamMember(c.Context(), args[0], api.TeamInviteRequest{OperationID: newIdempotencyKey(), ExpectedGeneration: generation, Email: email})
		if err != nil {
			return teamSeatFailure(err)
		}
		jsonOutput, _ := c.Flags().GetBool("json")
		if jsonOutput {
			return json.NewEncoder(c.OutOrStdout()).Encode(invite)
		}
		// The invitation stands either way, so a failed look-up only costs the link.
		link := ""
		if invite.URL == "" {
			if configuration, configErr := client.ClientConfiguration(c.Context()); configErr == nil && configuration.ConsoleURL != "" {
				link = strings.TrimRight(configuration.ConsoleURL, "/") + "/team?invitation=" + url.QueryEscape(invite.InvitationID)
			}
		}
		out, expires := c.OutOrStdout(), invite.ExpiresAt.Format("2006-01-02T15:04:05Z07:00")
		if invite.Resent && invite.URL == "" {
			_, err = fmt.Fprintf(out, "Invitation re-sent to %s; invitation %s now expires %s.\n", email, invite.InvitationID, expires)
		} else {
			_, err = fmt.Fprintf(out, "Invited %s to %s as member; invitation %s expires %s.\n", invite.Email, invite.TeamID, invite.InvitationID, expires)
		}
		if err != nil {
			return err
		}
		switch {
		case invite.URL != "":
			_, err = fmt.Fprintf(out, "This server sends no email. Send them this link yourself: %s\n", invite.URL)
		case link != "":
			_, err = fmt.Fprintf(out, "They sign in with that address, verify it and accept here: %s\n", link)
		default:
			_, err = fmt.Fprintf(out, "They sign in with that address, verify it and run: pb team accept %s\n", invite.InvitationID)
		}
		return err
	}}
	teamGenerationFlag(c)
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

func teamAcceptCommand() *cobra.Command {
	c := &cobra.Command{Use: "accept <invitation>", Short: "Accept an invitation bound to this account", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(c *cobra.Command, args []string) error {
		if !validTeamCLIIdentifier(args[0]) {
			return localArgumentError("invitation must be a valid identifier")
		}
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		team, err := client.AcceptTeamInvitation(c.Context(), args[0], api.TeamAcceptRequest{OperationID: newIdempotencyKey()})
		if err != nil {
			return err
		}
		j, _ := c.Flags().GetBool("json")
		return writeTeamOutput(c, j, team)
	}}
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

func teamDeclineCommand() *cobra.Command {
	c := &cobra.Command{Use: "decline <invitation>", Short: "Decline an invitation bound to this account", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(c *cobra.Command, args []string) error {
		if !validTeamCLIIdentifier(args[0]) {
			return localArgumentError("invitation must be a valid identifier")
		}
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		invitation, err := client.DeclineTeamInvitation(c.Context(), args[0], api.TeamAcceptRequest{OperationID: newIdempotencyKey()})
		if err != nil {
			return err
		}
		if jsonOutput, _ := c.Flags().GetBool("json"); jsonOutput {
			return json.NewEncoder(c.OutOrStdout()).Encode(invitation)
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "Declined invitation %s to %s.\n", invitation.InvitationID, invitation.TeamID)
		return err
	}}
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

func teamCancelInviteCommand() *cobra.Command {
	c := &cobra.Command{Use: "cancel-invite <team> <invitation>", Short: "Cancel an outstanding invitation", Args: commandArgs(cobra.ExactArgs(2)), RunE: func(c *cobra.Command, args []string) error {
		if !validTeamCLIIdentifier(args[0]) || !validTeamCLIIdentifier(args[1]) {
			return localArgumentError("team and invitation must be valid identifiers")
		}
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		generation, err := currentTeamGeneration(c, client, args[0])
		if err != nil {
			return err
		}
		out, err := client.CancelTeamInvitation(c.Context(), args[0], args[1], api.TeamMutationRequest{OperationID: newIdempotencyKey(), ExpectedGeneration: generation, Action: "cancel"})
		if err != nil {
			return err
		}
		j, _ := c.Flags().GetBool("json")
		if j {
			return json.NewEncoder(c.OutOrStdout()).Encode(out)
		}
		return writeTeamOutput(c, false, out)
	}}
	teamGenerationFlag(c)
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

func teamMutationCommand(action string) *cobra.Command {
	use := action + " <team>"
	exact := 1
	if action == "role" {
		use = "role <team> <account> <admin|billing|auditor|member>"
		exact = 3
	} else if action == "remove" || action == "transfer" {
		use = action + " <team> <account>"
		exact = 2
	}
	short := map[string]string{
		"role":     "Change a team member's role",
		"remove":   "Remove a team member",
		"leave":    "Leave a team",
		"transfer": "Transfer team ownership",
		"delete":   "Delete a team",
	}[action]
	c := &cobra.Command{Use: use, Short: short, Args: commandArgs(cobra.ExactArgs(exact)), RunE: func(c *cobra.Command, args []string) error {
		if !validTeamCLIIdentifier(args[0]) || len(args) > 1 && !validTeamAccount(args[1]) {
			return localArgumentError("name the team by its ID and the member by email address or account ID")
		}
		in := api.TeamMutationRequest{OperationID: newIdempotencyKey(), Action: action}
		if action == "role" {
			if !slices.Contains([]string{"admin", "billing", "auditor", "member"}, args[2]) {
				return localArgumentError("role must be admin, billing, auditor or member")
			}
			in.AccountID, in.Role = args[1], args[2]
		} else if action == "remove" || action == "transfer" {
			in.AccountID = args[1]
		}
		if action == "delete" {
			// Asked before anything is sent; the name is looked up only when a person is there to type it.
			if err := confirmPermanent(c, "Delete the team "+args[0]+"?", teamName(c, args[0])); err != nil {
				return err
			}
			in.Confirmation = args[0]
		}
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		if in.Role == "billing" {
			if configuration, err := client.ClientConfiguration(c.Context()); err != nil {
				return err
			} else if !slices.Contains(configuration.Features, serverfeature.Billing) {
				return localArgumentError("this server has no billing, so no billing role: use admin, auditor or member")
			}
		}
		if in.ExpectedGeneration, err = currentTeamGeneration(c, client, args[0]); err != nil {
			return err
		}
		if in.AccountID, err = teamAccountID(c.Context(), client, args[0], in.AccountID); err != nil {
			return err
		}
		team, err := client.MutateTeam(c.Context(), args[0], in)
		if err != nil {
			var apiErr *api.APIError
			if action == "delete" && errors.As(err, &apiErr) && apiErr.Code == "team_suspended" {
				fmt.Fprintln(c.ErrOrStderr(), "Only support can delete a suspended team. If you are its only member, it also goes when you delete your account.")
			}
			return policyRefusal(c, err)
		}
		if j, _ := c.Flags().GetBool("json"); j {
			return writeTeamOutput(c, j, team)
		}
		_, err = fmt.Fprintln(c.OutOrStdout(), teamMutationMessage(action, args))
		return err
	}}
	teamGenerationFlag(c)
	if action == "delete" {
		addYesFlag(c)
	}
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

// teamMutationMessage says what a team change did.
func teamMutationMessage(action string, args []string) string {
	switch action {
	case "role":
		return fmt.Sprintf("%s is now %s in %s.", args[1], args[2], args[0])
	case "remove":
		return fmt.Sprintf("%s is no longer in %s.", args[1], args[0])
	case "transfer":
		return fmt.Sprintf("%s now owns %s.", args[1], args[0])
	case "leave":
		return "You left " + args[0] + "."
	}
	return "Deleted " + args[0] + "."
}

func teamGrantCommand() *cobra.Command {
	c := &cobra.Command{Use: "grant <team> <account> <env|tunnel> <resource> <permission>", Short: "Set or revoke an explicit resource permission", Args: commandArgs(cobra.ExactArgs(5)), RunE: func(c *cobra.Command, args []string) error {
		active, _ := c.Flags().GetBool("active")
		if err := validateTeamResource(args[2], args[4]); err != nil {
			return err
		}
		if !validTeamCLIIdentifier(args[0]) || !validTeamAccount(args[1]) || !validTeamCLIIdentifier(args[3]) {
			return localArgumentError("name the team and resource by ID and the member by email address or account ID")
		}
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		generation, err := currentTeamGeneration(c, client, args[0])
		if err != nil {
			return err
		}
		account, err := teamAccountID(c.Context(), client, args[0], args[1])
		if err != nil {
			return err
		}
		team, err := client.GrantTeamResource(c.Context(), args[0], api.TeamGrantRequest{OperationID: newIdempotencyKey(), ExpectedGeneration: generation, AccountID: account, ResourceKind: args[2], ResourceID: args[3], Permission: args[4], Active: active})
		if err != nil {
			return policyRefusal(c, err)
		}
		j, _ := c.Flags().GetBool("json")
		return writeTeamOutput(c, j, team)
	}}
	teamGenerationFlag(c)
	c.Flags().Bool("active", true, "grant permission; set false to revoke")
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

func teamAttachCommand() *cobra.Command {
	c := &cobra.Command{Use: "attach <team> tunnel <resource>", Short: "Attach or detach an explicitly selected personal resource", Args: commandArgs(cobra.ExactArgs(3)), RunE: func(c *cobra.Command, args []string) error {
		if args[1] != "tunnel" {
			return localArgumentError("only tunnels may be attached: pb team attach <team> tunnel <resource>")
		}
		for _, v := range args {
			if !validTeamCLIIdentifier(v) {
				return localArgumentError("team, kind, and resource must be valid identifiers")
			}
		}
		active, _ := c.Flags().GetBool("active")
		client, err := backendForCommand(c)
		if err != nil {
			return err
		}
		generation, err := currentTeamGeneration(c, client, args[0])
		if err != nil {
			return err
		}
		team, err := client.AttachTeamResource(c.Context(), args[0], api.TeamAttachRequest{OperationID: newIdempotencyKey(), ExpectedGeneration: generation, ResourceKind: args[1], ResourceID: args[2], Active: active})
		if err != nil {
			return err
		}
		j, _ := c.Flags().GetBool("json")
		return writeTeamOutput(c, j, team)
	}}
	teamGenerationFlag(c)
	c.Flags().Bool("active", true, "attach resource; set false to detach")
	c.Flags().Bool("json", false, "print canonical JSON")
	return c
}

func teamGenerationFlag(c *cobra.Command) {
	c.Flags().Uint64("generation", 0, "refuse the change unless this is the team's current generation (default: the current one)")
}

// currentTeamGeneration is --generation when given (scripts that must not overwrite a change they have not seen), else
// the team's generation now.
func currentTeamGeneration(c *cobra.Command, client *api.Client, team string) (uint64, error) {
	if generation, _ := c.Flags().GetUint64("generation"); generation != 0 {
		return generation, nil
	}
	current, err := client.GetTeam(c.Context(), team)
	return current.Generation, err
}

// teamName is what a person types to confirm a permanent delete in a team.
func teamName(c *cobra.Command, team string) func() (string, error) {
	return func() (string, error) {
		client, err := backendForCommand(c)
		if err != nil {
			return "", err
		}
		current, err := client.GetTeam(c.Context(), team)
		return firstNonEmpty(current.Name, team), err
	}
}

// validTeamAccount accepts how a member may be named: account ID or email address.
func validTeamAccount(value string) bool {
	address, err := mail.ParseAddress(value)
	return validTeamCLIIdentifier(value) || err == nil && address.Address == value
}

// teamAccountID turns a member's email address into the account ID the API takes; an ID passes through.
func teamAccountID(ctx context.Context, client *api.Client, team, value string) (string, error) {
	if !strings.Contains(value, "@") {
		return value, nil
	}
	members, err := client.ListTeamMembers(ctx, team)
	if err != nil {
		return "", err
	}
	for _, member := range members {
		if member.Active && strings.EqualFold(member.Email, value) {
			return member.AccountID, nil
		}
	}
	return "", localArgumentError(value + " is not a member of " + team + "; see `pb team get " + team + "`")
}

func validTeamCLIIdentifier(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.' && r != ':' {
			return false
		}
	}
	return true
}
func validateTeamResource(kind, permission string) error {
	switch kind {
	case "env":
		if permission == "read" || permission == "write" {
			return nil
		}
	case "tunnel":
		// Inspector actions are exact-match: use/manage imply neither
		// inspect nor replay, and inspect does not imply replay.
		if permission == "use" || permission == "manage" || permission == "inspect" || permission == "replay" {
			return nil
		}
	}
	return localArgumentError("permission must be read/write for env or use/manage/inspect/replay for tunnel")
}
func teamInvitationsCommand() *cobra.Command {
	command := &cobra.Command{Use: "invitations [team]", Short: "Discover pending invitations received by you or administered for a team", Args: commandArgs(cobra.MaximumNArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		team := ""
		if len(args) > 0 {
			team = args[0]
			if !validTeamCLIIdentifier(team) {
				return localArgumentError("use an exact team ID")
			}
		}
		client, err := backendForCommand(command)
		if err != nil {
			return err
		}
		maxItems, err := listPagingMax(command)
		if err != nil {
			return err
		}
		q, _ := command.Flags().GetString("q")
		items, total, err := client.TeamInvitationsPage(command.Context(), team, url.Values{"q": {q}}, maxItems)
		if err != nil {
			return err
		}
		// The JSON stays a list; the footer on stderr says when it is not the whole list.
		defer writeListFooter(command.ErrOrStderr(), len(items), total, "invitations")
		if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
			return json.NewEncoder(command.OutOrStdout()).Encode(items)
		}
		if len(items) == 0 {
			_, err = fmt.Fprintln(command.OutOrStdout(), "No pending invitations.")
			return err
		}
		return writeTeamInvitations(command.OutOrStdout(), items)
	}}
	command.Flags().Bool("json", false, "print canonical JSON")
	command.Flags().String("q", "", "filter by email or ID")
	addListPaging(command)
	return command
}
func teamInvitationShowCommand() *cobra.Command {
	command := &cobra.Command{Use: "invitation <invitation>", Short: "Show an invitation you may receive or administer", Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
		if !validTeamCLIIdentifier(args[0]) {
			return localArgumentError("use an exact invitation ID")
		}
		client, err := backendForCommand(command)
		if err != nil {
			return err
		}
		item, err := client.GetTeamInvitation(command.Context(), args[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(command.OutOrStdout()).Encode(item)
	}}
	return command
}

func teamInvitationRecipient(invitation api.TeamInvitation) string {
	if invitation.Email != "" {
		return invitation.Email
	}
	return invitation.AccountID
}

func teamInvitationState(invitation api.TeamInvitation) string {
	if invitation.State == "pending" && invitation.Email != "" && invitation.AccountID == "" {
		return "pending (verify email to accept)"
	}
	return invitation.State
}
