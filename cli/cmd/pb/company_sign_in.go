package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// A team can want its members to sign in at their company. That happens on the team's page in the console, in any
// browser on any device, and counts for the account everywhere: pb shows the page and asks the server until it is done.

// companySignIn asks for team's company sign-in, opens its page and waits until account has it. A script gets an error
// that names the command instead.
func companySignIn(command *cobra.Command, client *api.Client, account string, team clientapi.Workspace) error {
	ctx := command.Context()
	if !hostDependenciesOf(ctx).isTerminal() { // pb switch has no --json
		return &api.APIError{Status: http.StatusForbidden, Code: api.TeamSSORequiredCode, Team: team.ID}
	}
	yes, err := homeDependenciesOf(ctx).confirm(prompt.ConfirmOptions{
		Context: ctx, Title: team.Name + " needs company sign-in", Description: "Sign in to " + team.Name + " in your browser?",
		Stdin: os.Stdin, Output: command.ErrOrStderr(),
	})
	if err != nil {
		return err
	}
	if !yes {
		return prompt.ErrCanceled
	}
	title, page := "Sign in to "+team.Name, ""
	inMenu := selector.ScreenActive()
	prepare := func(ctx context.Context) (err error) { page, err = companySignInPage(ctx, client, team.ID); return err }
	if inMenu {
		err = homeLoading(command, title, "Getting the sign-in page", prepare)
	} else {
		err = prepare(ctx)
	}
	if err != nil || page == "" {
		return err
	}
	if account == "" {
		account = "this computer uses"
	}
	wait := func(ctx context.Context) error { return awaitCompanySignIn(ctx, client, team.ID) }
	if inMenu {
		_ = openBrowserInteractive(ctx, false, page) // the page below has the link either way
		return homeLoading(command, title, "Waiting for your company sign-in\n\nUse the Paperboat account "+account+". The page opens on any device:\n"+page, wait)
	}
	stderr := command.ErrOrStderr()
	fmt.Fprintf(stderr, "Sign in to %s with the Paperboat account %s. This link works on any device:\n\n  %s\n\n", team.Name, account, page)
	if openBrowserInteractive(ctx, false, page) != nil {
		fmt.Fprintln(stderr, "Could not open a browser. Use the link above.")
	}
	end := hostruntimecmd.StartWaitStep(stderr, "Waiting for your company sign-in...")
	err = wait(ctx)
	end(err == nil)
	return err
}

// tokenNeedsApproval is the refusal of an API token in a team that wants a company sign-in: the token's person approves it
// in the console, and a sign-in here would change nothing.
func tokenNeedsApproval(command *cobra.Command, profile config.Profile) error {
	if !profile.ServerAuthorized || isRecipeMachine(command) { // the server judges a recipe login by its person's sign-in
		return nil
	}
	return &api.APIError{Status: http.StatusForbidden, Code: api.TeamApprovalRequiredCode}
}

// companySignInPage is where the account signs in to team, or "" when it needs no sign-in there (any more).
func companySignInPage(ctx context.Context, client *api.Client, team string) (string, error) {
	if needed, err := needsCompanySignIn(ctx, client, team); err != nil || !needed {
		return "", err
	}
	configuration, err := client.ClientConfiguration(ctx)
	if err != nil {
		return "", err
	}
	page := configuration.TeamSignInURL(team)
	if page == "" {
		return "", browserLoginFailure{message: "This server has no console to sign in on. Ask whoever runs it.", cause: errors.New("no console address")}
	}
	return page, nil
}

// companySignInPageHere is companySignInPage for the login of this computer, for the menu bar.
func companySignInPageHere(ctx context.Context, command *cobra.Command, team string) (string, error) {
	client, err := backendForCommand(command)
	if err != nil {
		return "", err
	}
	page, err := companySignInPage(ctx, client, team)
	if err != nil || page == "" {
		return "", err
	}
	_, _, profile, err := e2eeWorkspaceIdentity(actionContext(command, nil))
	if err != nil {
		return "", err
	}
	return page, tokenNeedsApproval(command, profile)
}

// loginEnded is the server's refusal of this login itself, heard from a request or from the renewal.
func loginEnded(err error) bool {
	var signedOut *sessionauth.SignedOutError
	return errors.Is(err, api.ErrUnauthenticated) || errors.As(err, &signedOut)
}

func needsCompanySignIn(ctx context.Context, client *api.Client, team string) (bool, error) {
	listed, err := client.ListWorkspaces(ctx)
	if err != nil {
		return false, err
	}
	index := slices.IndexFunc(listed.Items, func(item clientapi.Workspace) bool { return item.ID == team })
	if index < 0 {
		return false, browserLoginFailure{message: "You are not a member of " + team + " any more.", cause: errors.New("the team left the account's workspaces")}
	}
	return listed.Items[index].NeedsSignIn(), nil
}

// awaitCompanySignIn returns once the account is signed in to team, on whichever device. A lost connection does not end
// the wait; ctx and companySignInWait do.
func awaitCompanySignIn(ctx context.Context, client *api.Client, team string) error {
	timings := timingsOf(ctx)
	bounded, cancel := context.WithTimeout(ctx, timings.companySignInWait)
	defer cancel()
	var lost error
	for {
		needed, err := needsCompanySignIn(bounded, client, team)
		var refused *api.APIError
		var gone browserLoginFailure
		switch {
		case err == nil && !needed:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case loginEnded(err):
			// The person made an account of their company their own in the browser, which ends its earlier logins: this one too.
			return api.ErrUnauthenticated
		case err != nil && (errors.As(err, &gone) || errors.As(err, &refused) && !refused.Retryable()):
			return err
		case err != nil:
			lost = err
		}
		timer := time.NewTimer(timings.companySignInPoll)
		select {
		case <-timer.C:
		case <-bounded.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return browserLoginFailure{message: "You did not finish the company sign-in for " + team + " in time. Choose the team again to start over.", cause: errors.Join(bounded.Err(), lost)}
		}
	}
}
