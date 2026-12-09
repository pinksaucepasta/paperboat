package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/spf13/cobra"
)

// sshTrustCommand is `pb ssh trust`: on Windows SYSTEM writes PaperboatSshd's CAs and trusts only CA sets signed for
// the account an administrator confirmed. pb pair and recipe pairing name it; this names it after a fresh sign-in.
func sshTrustCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "trust",
		Short: "Let managed SSH on this Windows computer trust your Paperboat account (administrator)",
		Long: "Let managed SSH on this Windows computer trust a Paperboat account.\n\n" +
			"On Windows, Paperboat's SSH server trusts only certificate authorities the server signed for one owner account, " +
			"confirmed by an administrator: pb pair and recipe pairing name it. When pb ssh to this machine says to run pb ssh " +
			"trust, run it in an elevated terminal (Run as administrator). It asks you to sign in in a browser with the account " +
			"to trust (your saved session is not used), shows that account's email and id and asks you to confirm; the Paperboat " +
			"service checks the sign-in with the server itself. Outside a terminal pass --yes with that --account id.",
		Args: commandArgs(cobra.NoArgs),
		RunE: actionSSHTrust,
	}
	command.Flags().Bool("yes", false, "trust without asking (needs --account; counts only when started from an elevated terminal)")
	command.Flags().String("account", "", "the account id --yes must match")
	return command
}

// Test seams.
var (
	sshTrustWindows  = runtime.GOOS == "windows"
	sshTrustElevated = elevation.IsCurrentProcessElevated
	sshTrustInstall  = statedir.ReadInstall
	sshTrustSignIn   = trustSignIn
	sshTrustParent   = elevation.IsParentProcessElevated
	sshTrustConsole  = hostruntimecmd.ConsoleConfirms
)

// trustSession is pb ssh trust's own sign-in: the account and its access token, and end, which revokes it.
type trustSession struct {
	api.Me
	AccessToken string
	end         func()
}

func actionSSHTrust(command *cobra.Command, _ []string) error {
	if !sshTrustWindows {
		return localArgumentError("pb ssh trust is for Windows: on this system managed SSH needs no administrator step")
	}
	if !sshTrustElevated() {
		return localArgumentError("pb ssh trust needs an elevated terminal: open one with Run as administrator, then run pb ssh trust again")
	}
	// The server comes from root's install record (only an administrator writes it), never the user's config.
	install, err := sshTrustInstall()
	if err != nil {
		return fmt.Errorf("read this computer's Paperboat install: %w", err)
	}
	ctx := command.Context()
	session, err := sshTrustSignIn(ctx, install.ControlURL, command.ErrOrStderr())
	if err != nil {
		return err
	}
	defer session.end()
	host, _ := os.Hostname()
	yes, _ := command.Flags().GetBool("yes")
	account, _ := command.Flags().GetString("account")
	in, out := command.InOrStdin(), command.ErrOrStderr()
	fmt.Fprintf(out, "This computer: %s\n", host)
	confirm := hostruntimecmd.OwnerConfirmation{Command: "pb ssh trust", Server: install.ControlURL, Yes: yes, Account: account,
		YesAllowed: sshTrustParent(), In: in, Terminal: sshTrustConsole(in, out), Out: out}
	if err := confirm.Confirm(session.ID, session.Email); err != nil {
		return err
	}
	// paperboatd asks the server itself which account this token is and binds it only if it is this id and email.
	args, err := json.Marshal(adminapi.BindOwnerArgs{AccountID: session.ID, Email: session.Email, AccessToken: session.AccessToken})
	if err != nil {
		return err
	}
	if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpBindOwner, Args: args}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Managed SSH on %s now trusts %s (account %s).\n", host, session.Email, session.ID)
	return err
}

// trustSignIn is a device sign-in of pb ssh trust's own against root's control URL: the person signs in in a browser
// with the account to trust. It never uses the saved session or the machine registration, which the login user can
// change. The session is revoked when pb ssh trust ends (end).
func trustSignIn(ctx context.Context, controlURL string, out io.Writer) (trustSession, error) {
	hc := &http.Client{Transport: httptransport.Default(), Timeout: 30 * time.Second}
	host, _ := os.Hostname()
	authorization, err := api.DeviceAuthorize(ctx, controlURL, "pb ssh trust on "+host, "desktop", runtime.GOOS, api.DeviceJoin{}, hc)
	if err != nil {
		return trustSession{}, friendlyCommandError(err)
	}
	if err := validateApprovalURL(authorization); err != nil {
		return trustSession{}, err
	}
	fmt.Fprintf(out, "Sign in with the Paperboat account managed SSH on this computer should trust:\n\n  %s\n\nCode: %s\n\n",
		authorization.VerificationURIComplete, authorization.UserCode)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(authorization.ExpiresIn)*time.Second)
	defer cancel()
	interval := time.Duration(authorization.Interval) * time.Second
	for {
		select {
		case <-ctx.Done():
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = api.CancelDeviceLogin(cleanup, controlURL, authorization.DeviceCode, hc)
			stop()
			return trustSession{}, errors.New("the sign-in was not approved in time; nothing was trusted")
		case <-time.After(interval):
		}
		tokens, err := api.PollDeviceLogin(ctx, controlURL, authorization.DeviceCode, hc)
		var refusal *api.APIError
		if errors.As(err, &refusal) && refusal.Code == "authorization_pending" {
			continue
		}
		if errors.As(err, &refusal) && refusal.Code == "slow_down" {
			interval = min(time.Minute, interval+5*time.Second)
			continue
		}
		if err != nil {
			return trustSession{}, fmt.Errorf("sign in: %w", friendlyCommandError(err))
		}
		end := func() {
			revoke, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			_ = api.RevokeToken(revoke, controlURL, tokens.RefreshToken, hc)
		}
		me, err := api.New(controlURL, config.Credential{AccessToken: tokens.AccessToken, TokenType: tokens.TokenType}, hc).Me(ctx)
		if err == nil && (me.ID == "" || me.Email == "") {
			err = errors.New("the server named no account")
		}
		if err != nil {
			end()
			return trustSession{}, fmt.Errorf("read the signed-in account: %w", friendlyCommandError(err))
		}
		return trustSession{Me: me, AccessToken: tokens.AccessToken, end: end}, nil
	}
}
