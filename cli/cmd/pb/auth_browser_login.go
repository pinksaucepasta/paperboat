package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"github.com/spf13/cobra"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

func waitForLoginPoll(ctx context.Context, delay time.Duration) error {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func newLoginHTTPClient() *http.Client {
	return &http.Client{Transport: directTransport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// authBrowserLogin adds this computer to the account, or signs it in again when it is already added.
// "Start fresh" removes the old local setup and machine record first, then adds the computer again.
func authBrowserLogin(c *command.Context) error {
	// Before any sign-in, server request or fresh start: login adds this computer, which needs a supported Windows.
	if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
		return err
	}
	if cobraCommand, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command); ok {
		if err := refuseInvalidGivenServer(cobraCommand); err != nil {
			return err
		}
	}
	named := c.String("name") != "" || c.Uint("ssh-port") != 0
	if port := c.Uint("ssh-port"); port > 65535 {
		return localArgumentError("--ssh-port must be between 1 and 65535")
	} else if port != 0 && runtime.GOOS == "windows" {
		return localArgumentError("--ssh-port does not apply on Windows: Paperboat manages OpenSSH there")
	}
	token := strings.TrimSpace(c.String("api-token"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("PAPERBOAT_API_TOKEN"))
	}
	if token != "" {
		if named {
			return localArgumentError("an API token only signs in; --name and --ssh-port apply when login adds this computer")
		}
		if c.Bool("fresh") || c.Bool("reauth") || c.Bool("change-account") || c.Bool("no-browser") {
			return localArgumentError("an API token signs in without the browser; it cannot be combined with --fresh, --reauth, --change-account or --no-browser")
		}
		return apiTokenLogin(c, token)
	}
	if c.Bool("fresh") {
		if err := startFresh(c, true); err != nil {
			return err
		}
	}
	if named && !c.Bool("fresh") {
		warnLoginNamingUnused(c)
	}
	if server, err := loginServer(c); err == nil { // a bad address is browserLogin's to refuse
		if err := takeServerVersion(c.Context, c.ErrWriter, server); err != nil {
			return err
		}
	}
	err := browserLogin(c, nil)
	var removed *machineRemovedError
	if errors.As(err, &removed) {
		if _, err = fmt.Fprintf(c.ErrWriter, "This computer was removed from %s; adding it again.\n", removed.account); err != nil {
			return err
		}
		if err = startFresh(c, false); err != nil {
			return err
		}
		return browserLogin(c, &removed.resume)
	}
	return err
}

// warnLoginNamingUnused says before signing in that --name and --ssh-port only apply to a computer login adds.
func warnLoginNamingUnused(c *command.Context) {
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return // browserLogin reports it
	}
	if id, err := authDependenciesOf(c.Context).localMachineID(cfg); err == nil && id != "" {
		fmt.Fprintln(c.ErrWriter, "This computer is already added, so --name and --ssh-port are not applied. Rename it with pb machine rename; change its SSH port with pb setup --ssh-port.")
	}
}

// loginServer is the server this login signs in to.
func loginServer(c *command.Context) (string, error) {
	if server := strings.TrimSpace(c.String("server")); server != "" {
		return config.NormalizeServerURL(server)
	}
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return "", err
	}
	return config.NormalizeServerURL(cfg.ServerURL)
}

// browserLogin signs in. resume, set after a removed computer's setup was wiped, is the approved sign-in and
// enrollment to finish instead of asking for a new approval.
func browserLogin(c *command.Context, resume *config.BrowserLoginState) error {
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return err
	}
	issuer := cfg.ServerURL
	if v := strings.TrimSpace(c.String("server")); v != "" {
		issuer = v
	}
	if resume != nil {
		issuer = resume.Issuer // the wipe before a resume may have removed the config that named this server
	}
	issuer, err = config.NormalizeServerURL(issuer)
	if err != nil {
		return invocationError(err)
	}
	cfg.SetServer(issuer)
	deps := authDependenciesOf(c.Context)
	belongsTo, err := otherServer(issuer)
	if err != nil {
		return err
	}
	store, err := loginProfileStore(c.Context, c.ErrWriter, cfg, issuer)
	if err != nil {
		return err
	}
	if c.Bool("reauth") && c.Bool("change-account") {
		return localArgumentError("choose either --reauth or --change-account")
	}
	// G-33: the install command showed nothing for 18 s between "Installed pb" and the sign-in link. A live step
	// covers getting the link; it ends before any question and before the link is printed.
	endPrepare := func(bool) {}
	if !c.Bool("json") {
		endPrepare = hostruntimecmd.StartWaitStep(c.ErrWriter, "Getting a sign-in link...")
	}
	defer endPrepare(false)
	return loginInProgressFailure(store.WithBrowserLogin(issuer, func(state *config.BrowserLoginState, save func() error) error {
		switchedNotice := ""
		var approvedMe *api.Me // the account this process's own poll read with the approved session
		approvedHere := ""     // the account this process's own poll got the approval for, as AccountID below
		if resume != nil {
			*state = *resume
			if err := save(); err != nil {
				return err
			}
		}
		if state.Cancelled {
			if err := cancelBrowserLogin(c.Context, issuer, state, save); err != nil {
				return err
			}
		}
		if state.Activated && state.Enrollment != nil && !serverclock.Now().Before(state.Enrollment.ExpiresAt) {
			// Signed in, but adding the computer did not finish in time: this login starts over.
			*state = config.BrowserLoginState{}
			if err := save(); err != nil {
				return err
			}
		}
		old, e := store.Load(issuer)
		if e != nil && !errors.Is(e, config.ErrNoCredentials) {
			// Unreadable since the store was opened: sign in as if signed out (user decision 12-07).
			if err := store.AbandonLocalSignIn(issuer); err != nil {
				return err
			}
			old, e = config.Profile{}, config.ErrNoCredentials
		}
		if state.DeviceCode == "" {
			if e == nil && !c.Bool("reauth") && !c.Bool("change-account") {
				machineID, err := deps.localMachineID(cfg)
				if err != nil {
					return err
				}
				if machineID != "" {
					endPrepare(true) // a question may follow
				}
				if belongsTo != "" && signInStillAccepted(c.Context, store, issuer) {
					endPrepare(true)
					return printSignedInElsewhere(c, cfg, issuer, belongsTo, old.Account)
				}
				if machineID == "" {
					// Signed in, but this computer is not on the account yet: add it to the same account.
					state.ExpectedAccountID = old.Account.ID
				} else if proceed, err := offerLoginChoices(c, store, issuer, old, machineID, state); err != nil || !proceed {
					return err
				}
			} else if e == nil && c.Bool("reauth") {
				state.ExpectedAccountID = old.Account.ID
			}
			label, _ := os.Hostname()
			if label == "" {
				label = "Paperboat CLI"
			}
			join, err := loginJoin(c.Context, cfg, c.String("workspace"))
			if err != nil {
				return err
			}
			if join.Installation, err = config.InstallationID(statedir.ConfigDir()); err != nil {
				return fmt.Errorf("read this computer's installation id: %w", err)
			}
			a, err := api.DeviceAuthorize(c.Context, issuer, label, "desktop", runtime.GOOS, join, deps.httpClient())
			if err != nil {
				return friendlyCommandError(err)
			}
			if err = a.Validate(); err != nil {
				return err
			}
			state.Version = 1
			state.Issuer = issuer
			state.DeviceCode = a.DeviceCode
			state.ApprovalURL = a.VerificationURIComplete
			state.UserCode = a.UserCode
			state.Interval = a.Interval
			state.ExpiresAt = time.Now().UTC().Add(time.Duration(a.ExpiresIn) * time.Second)
			if e == nil {
				state.PreviousSessionID = old.CLIClientSessionID
			}
			if err = save(); err != nil {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Context), 5*time.Second)
				cleanupErr := api.CancelDeviceLogin(cleanupCtx, issuer, a.DeviceCode, deps.httpClient())
				cancel()
				return browserLoginFailure{message: "Pending login could not be saved; approval cleanup may be incomplete. Retry pb login or pb logout when connected.", cause: errors.Join(err, cleanupErr)}
			}
		}
		// A persisted issued response is completed before requesting or presenting another approval.
		endPrepare(true)
		if state.Credential == nil {
			if c.Bool("json") {
				if err := writeCLIJSON(c.Writer, map[string]any{"state": "approval_required", "approval_url": state.ApprovalURL, "expires_at": state.ExpiresAt}); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintf(c.ErrWriter, "Open this link on any device to sign in and approve this computer:\n\n  %s\n\nCode: %s (the page shows the same code)\n\n", state.ApprovalURL, state.UserCode); err != nil {
					return browserLoginFailure{message: "Login approval could not be displayed. Run pb login again to resume the saved approval.", cause: err}
				}
			}
			if !c.Bool("no-browser") {
				if err := openBrowserInteractive(c.Context, c.Bool("json"), state.ApprovalURL); err != nil {
					if _, writeErr := fmt.Fprintln(c.ErrWriter, "Could not open a browser. Use the link above on another device."); writeErr != nil {
						return browserLoginFailure{message: "Could not open the browser or print the sign-in link. Run `pb login` again to resume.", cause: errors.Join(err, writeErr)}
					}
					errorreport.Current().ObserveFailure(c.Context, "paperboat-cli", "login", "command", "command_failed", err)
				}
			}
			// A live step (spinner and elapsed seconds, or "still waiting" lines off a terminal) so the install
			// command never looks frozen while it waits for approval.
			endWait := func(bool) {}
			if !c.Bool("json") {
				endWait = hostruntimecmd.StartWaitStep(c.ErrWriter, "Waiting for approval...")
			}
			defer endWait(false)  // early returns; a no-op once the wait ended below
			var lastFailure error // of a poll that got no answer; the approval stays valid until it expires
			for state.Credential == nil {
				if err := c.Context.Err(); err != nil {
					return abortBrowserLogin(c.Context, issuer, state, save, err)
				}
				if !serverclock.Now().Before(state.ExpiresAt) {
					return abortBrowserLogin(c.Context, issuer, state, save, browserLoginFailure{message: "The sign-in link expired before it was approved. Run `pb login` again (or rerun the install command) to get a new link.", cause: errors.Join(errors.New("login link expired"), lastFailure)})
				}
				asked := time.Now()
				t, err := api.PollDeviceLogin(c.Context, issuer, state.DeviceCode, deps.httpClient())
				if err == nil {
					if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 {
						return abortBrowserLogin(c.Context, issuer, state, save, errors.New("server returned an invalid login session"))
					}
					expires := serverclock.Now().UTC().Add(time.Duration(t.ExpiresIn) * time.Second)
					state.Credential = &config.Credential{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType, ExpiresAt: expires}
					// Never save an unchecked account; retaining the device grant recovers ambiguous responses.
					me, meErr := api.New(issuer, *state.Credential, deps.httpClient()).Me(c.Context)
					if meErr != nil {
						state.Credential = nil
						return fmt.Errorf("approval received; run `pb login` to finish securely: %w", friendlyCommandError(meErr))
					}
					if me.ID == "" || me.Status != "active" {
						state.Credential = nil
						return abortBrowserLogin(c.Context, issuer, state, save, errors.New("the approved account is not active"))
					}
					if state.ExpectedAccountID != "" && me.ID != state.ExpectedAccountID {
						approved := firstNonEmpty(me.Email, me.DisplayName, me.ID)
						current := firstNonEmpty(old.Account.Email, old.Account.DisplayName, state.ExpectedAccountID)
						if c.Bool("reauth") {
							// --reauth pins the account: it proves the same account again, never switches.
							state.Credential = nil
							return abortBrowserLogin(c.Context, issuer, state, save, browserLoginFailure{message: "This computer is signed in as " + current + ", but the approval came from " + approved + ". Approve with " + current + ", or run pb login --change-account to switch this computer to " + approved + "."})
						}
						// Otherwise the approver's account is adopted, as `tailscale login` does (user decision 12-07); the line is
						// printed once the approval wait has ended, so its spinner does not erase it.
						switchedNotice = "Approved by " + approved + "; switching this computer from " + current + "."
						state.ExpectedAccountID = ""
					}
					if joined := t.Enrollment; joined != nil {
						// AccountID only here, where this process's own poll got the approval: it is never stored, so a
						// login resumed from the saved state (which another process of this user could have written)
						// pairs without it and the Windows pairing asks as before.
						state.Enrollment = &config.LoginEnrollment{BootstrapToken: joined.BootstrapToken, WorkspaceID: joined.WorkspaceID, Admission: joined.Admission, ExpiresAt: joined.ExpiresAt, AccountID: me.ID}
					}
					state.Profile = &config.Profile{Issuer: issuer, Account: config.Account{ID: me.ID, Email: me.Email, DisplayName: me.DisplayName}, CLIClientSessionID: t.CLIClientSessionID, AccessExpiresAt: expires}
					approvedHere, approvedMe = me.ID, &me
					if err = save(); err != nil {
						return fmt.Errorf("retain approved session; retry `pb login`: %w", err)
					}
					break
				}
				delay := api.DeviceLoginDelay(time.Duration(state.Interval)*time.Second, time.Since(asked))
				var aerr *api.APIError
				var syntax *json.SyntaxError
				var wrongType *json.UnmarshalTypeError
				if c.Context.Err() != nil {
					return abortBrowserLogin(c.Context, issuer, state, save, errors.Join(err, c.Context.Err(), context.Cause(c.Context)))
				} else if !errors.As(err, &aerr) && (errors.As(err, &syntax) || errors.As(err, &wrongType)) {
					// A complete answer that makes no sense (a captive portal's page) is not an interruption.
					return browserLoginFailure{message: "the server's answer could not be read; run `pb login` to resume the same approval", cause: err}
				} else if aerr == nil || aerr.Retryable() {
					// A held poll is open nearly all the time, so a dropped connection, a proxy restart or a 5xx meets it:
					// ask again after the interval, as the phone app does.
					lastFailure, delay = err, time.Duration(state.Interval)*time.Second
				} else {
					switch aerr.Code {
					case "authorization_pending":
					case "slow_down":
						state.Interval = min(60, state.Interval+5)
						delay = time.Duration(state.Interval) * time.Second
						if err = save(); err != nil {
							return err
						}
					case "access_denied", "expired_token", "invalid_grant", "invalid_client":
						return abortBrowserLogin(c.Context, issuer, state, save, browserLoginFailure{message: "login was denied or expired; run `pb login` again", cause: err})
					case api.WaitingForApprovalCode:
						return abortBrowserLogin(c.Context, issuer, state, save, browserLoginFailure{message: aerr.Message, cause: err})
					case api.ConfirmEmailFirstCode:
						return abortBrowserLogin(c.Context, issuer, state, save, friendlyCommandError(err))
					default:
						return fmt.Errorf("login is pending; retry `pb login`: %w", friendlyCommandError(err))
					}
				}
				if remaining := serverclock.Until(state.ExpiresAt); remaining < delay {
					delay = remaining
				}
				if err = deps.loginWait(c.Context, delay); err != nil {
					return abortBrowserLogin(c.Context, issuer, state, save, err)
				}
			}
			endWait(true)
		}
		// A previous attempt may have activated this session before daemon refresh
		// failed. Its durable credentials may already have rotated; never replay
		// the original approval over the active session.
		activated := e == nil && old.Account.ID == state.Profile.Account.ID && (state.Activated || old.CLIClientSessionID == state.Profile.CLIClientSessionID)
		if activated {
			if _, err = store.CredentialFor(issuer); err != nil {
				return fmt.Errorf("sign-in saved; unlock the credential store and retry `pb login`: %w", err)
			}
		}
		awaitContainerLocalAccess(c.Context, c.ErrWriter, c.Bool("json"))
		// A live step: completing the sign-in and refreshing the daemon can take up to a minute after approval.
		endFinish := func(bool) {}
		if !c.Bool("json") {
			endFinish = hostruntimecmd.StartWaitStep(c.ErrWriter, "Finishing sign-in...")
		}
		finished := false
		defer func() { endFinish(finished) }()
		if !activated {
			if !serverclock.Now().Before(state.Credential.ExpiresAt) {
				return abortBrowserLogin(c.Context, issuer, state, save, browserLoginFailure{message: "The approval expired before this computer finished signing in. Run pb login again.", cause: errors.New("approved login session expired")})
			}
			if switchedNotice != "" {
				if _, err := fmt.Fprintln(c.ErrWriter, switchedNotice); err != nil {
					return err
				}
			}
			if state.Enrollment == nil {
				// Before activating: the wipe re-adding needs would also remove this session's new E2EE identity. Only
				// the server's 410 for this account's own record re-adds (a token-paired, revoked machine signs in fine),
				// or an adopted account on a computer added to the previous one: its record is not the new account's.
				adopted := e == nil && old.Account.ID != "" && old.Account.ID != state.Profile.Account.ID
				if readd := readdRemovedComputer(c, cfg, issuer, state, adopted, approvedHere); readd != nil {
					return readd
				}
			}
			if _, err = auth.CompleteLogin(c.Context, auth.LoginCompletion{Store: store, Client: api.New(issuer, *state.Credential, deps.httpClient()), Issuer: issuer, Credential: *state.Credential, SessionID: state.Profile.CLIClientSessionID, ExpectedAccountID: state.Profile.Account.ID, PreviousSessionID: &state.PreviousSessionID, AllowAccountChange: true, Me: approvedMe}); err != nil {
				return fmt.Errorf("sign-in not activated; retry `pb login`: %w", err)
			}
			state.Activated = true
			if err = save(); err != nil {
				return fmt.Errorf("sign-in saved; retry `pb login` to finish: %w", err)
			}
		}
		if err = cfg.Save(); err != nil {
			return fmt.Errorf("sign-in saved; retry `pb login` to finish configuration: %w", err)
		}
		err = refreshSignedInDaemon(c.Context, cfg, e == nil && !activated && signInChanged(old.Account.ID, old.CLIClientSessionID, state.Profile.Account.ID, state.Profile.CLIClientSessionID))
		finished = err == nil
		endFinish(finished) // before any re-add or the result lines
		if err != nil {
			return browserLoginFailure{message: daemonRefreshFailureMessage(err), cause: err}
		}
		account := state.Profile.Account
		pinServiceOwner(c.Context, c.ErrWriter, store, issuer, account)
		joinedWorkspace, joinedAdmission := "", ""
		if state.Enrollment != nil {
			if err = deps.pairLoginDevice(c, issuer, state.Enrollment); err != nil {
				return browserLoginFailure{message: "Signed in, but this computer could not be added: " + err.Error() + ". Run pb login again to retry.", cause: err}
			}
			joinedWorkspace, joinedAdmission = state.Enrollment.WorkspaceID, state.Enrollment.Admission
		}
		*state = config.BrowserLoginState{}
		if err = save(); err != nil {
			return fmt.Errorf("signed in; retry `pb login` to clear recovery: %w", err)
		}
		if err = drainPendingRevocations(c.Context, issuer, store); err != nil {
			if !errorreport.HTTPAttemptObserved(err) {
				errorreport.Current().ObserveFailure(c.Context, "paperboat-cli", "login", "control_request", "control_request_failed", err)
			}
			if _, writeErr := fmt.Fprintln(c.ErrWriter, "Signed in. Previous session revocation is pending; `pb logout` will retry it."); writeErr != nil {
				return browserLoginFailure{message: "Sign-in succeeded, but revocation recovery guidance could not be displayed. Run pb logout to retry pending revocation.", cause: errors.Join(err, writeErr)}
			}
		}
		noteAgentSkill(cfg, c.ErrWriter)
		if belongsTo != "" {
			return printSignedInElsewhere(c, cfg, issuer, belongsTo, account)
		}
		if c.Bool("json") {
			result := map[string]any{"signed_in": true, "account": account}
			if joinedWorkspace != "" {
				result["added_to_workspace"] = joinedWorkspace
				result["admission"] = joinedAdmission
			}
			return writeCLIJSON(c.Writer, result)
		}
		if _, err = fmt.Fprintf(c.Writer, "Signed in as %s.\n", firstNonEmpty(account.Email, account.DisplayName, account.ID)); err != nil || joinedWorkspace == "" {
			return err
		}
		device := firstNonEmpty(machinename.Sanitize(c.String("name")), loginDeviceName(), "this computer")
		added := fmt.Sprintf("Added %s to %s.", device, workspaceLabel(joinedWorkspace))
		if joinedAdmission == "pending" {
			added = fmt.Sprintf("Added %s. Waiting for an owner or admin of %s to accept it.", device, workspaceLabel(joinedWorkspace))
		}
		_, err = fmt.Fprintln(c.Writer, added)
		return err
	}))
}

// loginInProgressFailure names a concurrent sign-in on this profile instead of a bare local_io failure (test-m
// 2026-11-16: two logins at once ended one with only "could not finish the command").
func loginInProgressFailure(err error) error {
	if errors.Is(err, config.ErrLoginInProgress) {
		return browserLoginFailure{message: "Another pb login is running for this profile. Finish or cancel it (Ctrl-C), then run pb login again.", cause: err}
	}
	return err
}

type browserLoginFailure struct {
	message string
	cause   error
}

func (e browserLoginFailure) Error() string { return e.message }
func (e browserLoginFailure) Unwrap() error { return e.cause }

func cancelBrowserLogin(ctx context.Context, issuer string, s *config.BrowserLoginState, save func() error) error {
	if s.DeviceCode == "" {
		return nil
	}
	s.Cancelled = true
	if err := save(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := api.CancelDeviceLogin(ctx, issuer, s.DeviceCode, authDependenciesOf(ctx).httpClient()); err != nil {
		return browserLoginFailure{message: "login cancellation is pending; retry `pb login` or `pb logout` when connected", cause: err}
	}
	*s = config.BrowserLoginState{}
	return save()
}
func abortBrowserLogin(ctx context.Context, issuer string, s *config.BrowserLoginState, save func() error, cause error) error {
	return errors.Join(cause, cancelBrowserLogin(ctx, issuer, s, save))
}

// daemonRefreshFailureMessage says what to do when the installed daemon could not refresh after sign-in. A daemon
// that answers "signed out" after a fresh sign-in lost its enrollment (the machine was revoked); signing in again
// cannot restore it, so it gets the existing recovery instead of "run pb login again".
func daemonRefreshFailureMessage(err error) string {
	var remote *localapi.RemoteError
	if errors.As(err, &remote) && remote.Code == localapi.AuthenticationRequiredCode {
		return "Sign-in is saved, but this computer's Paperboat service is not enrolled any more. Run pb login --fresh to remove this computer's setup and add it again."
	}
	return "Sign-in is saved, but the installed daemon could not refresh. Run pb login again to finish, or pb doctor to check recovery."
}

// loginProfileStore opens the profile store a sign-in writes to. Sign-in never depends on old local state
// and never stops to have the environment fixed (Tailscale model, user decision 12-07): when the system
// keyring cannot be used here (locked over SSH, none on a headless host) the protected file store takes
// over and one line says so; secrets left in the unusable keyring are abandoned, never read. A sign-in
// that cannot be read or recovered (revoked, half reset, damaged or wrongly owned files) is forgotten,
// so the caller asks for a new approval.
func loginProfileStore(ctx context.Context, w io.Writer, cfg *config.Config, issuer string) (config.ProfileStore, error) {
	if !cfg.Auth.AllowFileFallback && !authDependenciesOf(ctx).credentialStoreAvailable() {
		cfg.Auth.AllowFileFallback = true
		if err := cfg.Save(); err != nil {
			return config.ProfileStore{}, err
		}
		if w != nil {
			fmt.Fprintln(w, "The system keyring cannot be used in this session; Paperboat keeps this sign-in in its protected file store.")
		}
	}
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		return store, err
	}
	return store, store.PrepareSignIn(issuer)
}
