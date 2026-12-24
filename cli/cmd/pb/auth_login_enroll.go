package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/spf13/cobra"
)

// localMachineID is the machine this device already is on the configured server, or "" when it
// has not been added yet.
func localMachineID(cfg *config.Config) (string, error) {
	matches, err := localDaemonRegistrationMatches(cfg)
	if err != nil || !matches {
		return "", err
	}
	store, err := runtimeIdentityStore()
	if err != nil {
		return "", err
	}
	registration, err := store.Registration()
	if err != nil {
		return "", err
	}
	return registration.MachineID, nil
}

// loginJoin says what approving a login here means: a device that is not a machine yet joins the
// account (in the workspace given with --workspace, else the one chosen at approval); a machine
// that is already added only signs in again, and one that belongs to another server only signs in.
func loginJoin(ctx context.Context, cfg *config.Config, workspace string) (api.DeviceJoin, error) {
	machineID, err := authDependenciesOf(ctx).localMachineID(cfg)
	if err != nil {
		return api.DeviceJoin{}, err
	}
	if machineID != "" {
		return api.DeviceJoin{EnrolledMachineID: machineID}, nil
	}
	if belongsTo, err := otherServer(cfg.ServerURL); err != nil || belongsTo != "" {
		return api.DeviceJoin{}, err
	}
	return api.DeviceJoin{Enroll: true, Workspace: strings.TrimSpace(workspace)}, nil
}

// otherServer is the server this computer belongs to when that is not server, else "".
func otherServer(server string) (string, error) {
	belongsTo, err := registeredServer()
	if err != nil {
		return "", err
	}
	server, err = config.NormalizeServerURL(server)
	if err != nil || belongsTo == server {
		return "", err
	}
	return belongsTo, nil
}

// printSignedInElsewhere ends a sign-in on a computer that belongs to another server: only the command line changed.
func printSignedInElsewhere(c *command.Context, cfg *config.Config, issuer, belongsTo string, account config.Account) error {
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("signed in; retry `pb login` to finish configuration: %w", err)
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"signed_in": true, "account": account, "computer_belongs_to": belongsTo})
	}
	_, err := fmt.Fprintf(c.Writer, "Signed in to %s. This computer still belongs to %s and keeps its pb version.\n", serverHost(issuer), serverHost(belongsTo))
	return err
}

func serverHost(server string) string {
	if parsed, err := url.Parse(server); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return server
}

func loginDeviceName() string {
	name, err := os.Hostname()
	if err != nil || strings.TrimSpace(name) == "" {
		return ""
	}
	return machinename.FromHostname(name)
}

func workspaceLabel(id string) string {
	if id == "" || id == "personal" {
		return "Personal"
	}
	return id
}

// loginOwnerArguments are the Windows owner-confirmation flags for the account this login signed in as (a test seam).
var loginOwnerArguments = hostruntimecmd.LoginOwnerArguments

// bootstrapExecute runs the pairing bootstrap for pairLoginEnrollment; a var so tests can fake it.
var bootstrapExecute = hostruntimecmd.Execute

// pairLoginEnrollment adds this device to the account with the enrollment its approved login
// carried: the same pairing `pb pair` runs with a dashboard token.
func pairLoginEnrollment(c *command.Context, server string, enrollment *config.LoginEnrollment) error {
	if !serverclock.Now().Before(enrollment.ExpiresAt) {
		return errors.New("the approval to add this computer expired; run `pb login` again")
	}
	dir, err := os.MkdirTemp("", "pb-login-")
	if err != nil {
		return fmt.Errorf("prepare pairing: %w", err)
	}
	defer os.RemoveAll(dir)
	tokenFile := filepath.Join(dir, "enrollment-token")
	if err = writeLoginEnrollmentToken(tokenFile, enrollment.BootstrapToken); err != nil {
		return fmt.Errorf("prepare pairing: %w", err)
	}
	arguments := []string{"bootstrap", "--server", server, "--enrollment-token-file", tokenFile}
	arguments = append(arguments, loginOwnerArguments(enrollment.AccountID)...)
	if name := strings.TrimSpace(c.String("name")); name != "" {
		arguments = append(arguments, "--name", name)
	}
	if port := c.Uint("ssh-port"); port != 0 {
		arguments = append(arguments, "--ssh-port", strconv.FormatUint(uint64(port), 10))
	}
	// Progress and administrator prompts reach the terminal; JSON callers get only the final result.
	var failure boundedTailBuffer
	var out io.Writer = c.Writer
	errOut := hostruntimecmd.TerminalTee(c.ErrWriter, &failure)
	if c.Bool("json") {
		out, errOut = io.Discard, &failure
	}
	before, _ := configuredMachineID()
	if code := bootstrapExecute(c.Context, arguments, os.Stdin, out, errOut); code != 0 {
		created, _ := configuredMachineID()
		pairingFailed(c, before, created)
		return errors.New(runtimeFailureLine(failure.String(), "pairing failed"))
	}
	machineID, err := configuredMachineID()
	if err != nil {
		return fmt.Errorf("read paired machine registration: %w", err)
	}
	if err := finishMachineReplacement(c, machineID); err != nil {
		return err
	}
	for _, warning := range append(installedTrustWarnings(c.Context, c.ErrWriter, true), managedSSHInstallWarnings()...) {
		if _, err = fmt.Fprintln(c.ErrWriter, warning); err != nil {
			return err
		}
	}
	return nil
}

// localDaemonAwaitingEnrollment reports whether this computer's daemon says it is not enrolled. It only reads the
// local snapshot: a missing or unreachable daemon is not that state.
func localDaemonAwaitingEnrollment(ctx context.Context) bool {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return false
	}
	client, err := localapi.NewClient(paths.SocketPath, 2*time.Second)
	if err != nil {
		return false
	}
	snapshot, err := client.Snapshot(ctx)
	return err == nil && snapshot.DaemonState == "awaiting_enrollment"
}

// machineRemovedOnServer reports whether the server answers 410 user_machine_removed for this computer's machine
// with the saved sign-in. Any other answer, or no usable sign-in, is false: only the server's word starts a re-add.
func machineRemovedOnServer(ctx context.Context, store config.ProfileStore, issuer, machineID string) bool {
	credential, err := store.CredentialFor(issuer)
	if err != nil {
		return false
	}
	_, err = api.New(issuer, credential, authDependenciesOf(ctx).httpClient()).GetUserMachine(ctx, machineID)
	return api.IsMachineRemoved(err)
}

// offerLoginChoices tells a signed-in, already added computer where it stands. It reports whether login should go on
// to a new approval: only when the computer lost its enrollment or the sign-in is no longer accepted.
func offerLoginChoices(c *command.Context, store config.ProfileStore, issuer string, old config.Profile, machineID string, state *config.BrowserLoginState) (bool, error) {
	who := firstNonEmpty(old.Account.Email, old.Account.DisplayName, old.Account.ID)
	deps := authDependenciesOf(c.Context)
	if deps.daemonAwaitingEnrollment(c.Context) || machineRemovedOnServer(c.Context, store, issuer, machineID) {
		// The sign-in is valid but this computer's service lost its enrollment (or the server removed its record while
		// the service was stopped); signing in again alone cannot restore it. Approving again proves the account;
		// login then re-adds the computer once the server confirms its machine record is gone.
		state.ExpectedAccountID = old.Account.ID
		return true, nil
	}
	if !signInStillAccepted(c.Context, store, issuer) {
		// Revoked or unreadable: a new approval is the only way forward, so ask for it (user decision 12-07).
		return true, nil
	}
	// Already signed in and added: plain pb login is a successful no-op that says where this computer stands, as
	// `tailscale login` on a running node (user decision 12-07). --reauth, --change-account and --fresh change it.
	// On Windows the service pins this account for managed SSH again (a no-op when it already does).
	pinServiceOwner(c.Context, c.ErrWriter, store, issuer, old.Account)
	where := machineWorkspaceSummary(c.Context, store, issuer, machineID)
	if c.Bool("json") {
		result := map[string]any{"signed_in": true, "already_signed_in": true, "account": old.Account, "machine_id": machineID}
		if where != "" {
			result["workspace_summary"] = where
		}
		return false, writeCLIJSON(c.Writer, result)
	}
	summary := "Already signed in as " + who
	if where != "" {
		summary += " on " + where
	}
	_, err := fmt.Fprintln(c.Writer, summary+".")
	return false, err
}

// machineWorkspaceSummary names the workspaces a machine of this account is in ("Personal",
// "Personal, Acme", "Acme (waiting for an admin)"). Empty when it cannot be read.
func machineWorkspaceSummary(ctx context.Context, store config.ProfileStore, issuer, machineID string) string {
	credential, err := store.CredentialFor(issuer)
	if err != nil {
		return ""
	}
	client := api.New(issuer, credential, authDependenciesOf(ctx).httpClient())
	machines, err := client.ListUserMachines(ctx)
	if err != nil {
		return ""
	}
	parts := []string{"Personal"}
	for _, machine := range machines {
		if machine.ID == machineID && machine.OwnerTeamID != "" {
			parts = []string{}
		}
	}
	teams, err := client.ListTeams(ctx)
	if err != nil {
		return strings.Join(parts, ", ")
	}
	for _, team := range teams {
		name := firstNonEmpty(team.Name, team.TeamID)
		bindings, err := client.ListTeamMachines(ctx, team.TeamID)
		if err != nil {
			return strings.Join(parts, ", ")
		}
		for _, binding := range bindings {
			if binding.MachineID == machineID && (binding.Active || binding.OwnerTeamID == team.TeamID) {
				parts = append(parts, name)
			}
		}
		for _, request := range team.MachineRequests {
			if request.MachineID == machineID && request.State == "pending" {
				parts = append(parts, name+" (waiting for an admin)")
			}
		}
	}
	return strings.Join(parts, ", ")
}

// startFresh removes this computer's local setup and reinstalls the running executable, so login can add
// the computer again from nothing; the new pairing then replaces the old machine record.
func startFresh(c *command.Context, replacesRecord bool) error {
	// Before anything is wiped: the reinstall at the end would refuse, leaving this computer with nothing.
	if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
		return err
	}
	cobraCommand, ok := c.Context.Value(confirmationCommandKey{}).(*cobra.Command)
	if !ok {
		return errors.New("start fresh needs a CLI command context")
	}
	if replacesRecord {
		if _, err := installDependenciesOf(c.Context).rememberReplaced(); err != nil {
			return machineReplacementError{step: replaceStepRemember, cause: err}
		}
	} else if err := bootstrap.ClearReplacement(); err != nil {
		// The record is gone; an older reset's note would make pairing replace whatever it names. Cleared before
		// anything is wiped, so a failure here leaves the working setup untouched.
		return fmt.Errorf("clear the old replacement note before resetting this computer: %w", err)
	}
	leftSystemService := false
	if err := installDependenciesOf(c.Context).freshCleanup(cobraCommand); err != nil {
		// Re-adding a removed computer (no terminal or sudo, U5): its record is gone, so its old identity is dead and the
		// user-level part is wiped regardless; a root-owned piece that needs administrator rights is left in place and
		// named, never a reason to fail the sign-in (user decision 12-07). --fresh keeps the strict reset.
		if replacesRecord || !privilegedCleanupOnly(err) {
			return err
		}
		preserved, inboxErr := freshResetPreserved(cobraCommand)
		if inboxErr != nil {
			return err
		}
		if purgeErr := installDependenciesOf(c.Context).purgeUserState(cobraCommand, preserved); purgeErr != nil {
			return errors.Join(err, purgeErr)
		}
		leftSystemService = true
	}
	executable, source, err := installDependenciesOf(c.Context).runningSource()
	if err == nil {
		ctx, cancel := context.WithTimeout(c.Context, suppliedInstallTimeout(runtime.GOOS))
		_, err = installDependenciesOf(c.Context).installExecutable(ctx, executable, source, selectedInstallServer(cobraCommand))
		cancel()
	}
	if err != nil {
		if freshReinstallFatal(replacesRecord, err) {
			return fmt.Errorf("reinstall after cleanup: %w", err)
		}
		leftSystemService = true // sign-in still finishes; adding the computer then says what it needs
	}
	if leftSystemService {
		if _, err := fmt.Fprintln(c.ErrWriter, leftSystemServiceLine(runtime.GOOS, "pb login")); err != nil {
			return err
		}
	}
	if !replacesRecord {
		return nil
	}
	_, err = fmt.Fprintln(c.ErrWriter, "Removed this computer's setup. Adding it again; the new machine replaces the old record once it works.")
	return err
}

// machineRemovedError says the account this computer signed in to no longer has its machine record. It carries the
// sign-in and a new enrollment, so login can add the computer again once the old local setup is wiped.
type machineRemovedError struct {
	account string
	resume  config.BrowserLoginState
}

func (e *machineRemovedError) Error() string { return "this computer was removed from " + e.account }

// readdRemovedComputer decides, with an approved sign-in not yet activated and not adding this computer, whether the server removed or revoked
// its machine record (the signed-in account's own record; the server answers 410 user_machine_removed only then). It
// then asks for a new enrollment in the account's workspace, so login adds the computer again as a new machine, as
// `tailscale up` re-registers a node deleted in the admin panel. nil means not that case; a server refusal (plan
// limit, policy) is returned to the user. approvedBy is the account this process itself got the approval for ("" for
// a sign-in resumed from its saved state): only it may confirm the pairing's owner (LoginEnrollment.AccountID).
func readdRemovedComputer(c *command.Context, cfg *config.Config, issuer string, state *config.BrowserLoginState, adoptedAccount bool, approvedBy string) error {
	deps := authDependenciesOf(c.Context)
	machineID, err := deps.localMachineID(cfg)
	if err != nil || machineID == "" {
		return nil
	}
	ctx, credential, profile := c.Context, *state.Credential, *state.Profile
	client := api.New(issuer, credential, deps.httpClient())
	// Only the server's explicit "no such machine" counts: team-owned machines are not in the personal list, and a
	// refusal or a failure to answer proves nothing, so none of those may wipe a working setup.
	// An adopted account (approved by another account than this computer was added to) never owns the old record:
	// the computer is added again under the approver, as when the record was removed.
	if _, err = client.GetUserMachine(ctx, machineID); !adoptedAccount && !api.IsMachineRemoved(err) {
		return nil
	}
	account := firstNonEmpty(profile.Account.Email, profile.Account.DisplayName, profile.Account.ID)
	// The removed record's team is not kept anywhere once it is gone, so the workspace is the one the user named
	// with --workspace (else Personal). A team that no longer accepts this account falls back to Personal, said aloud.
	workspace := firstNonEmpty(strings.TrimSpace(c.String("workspace")), "personal")
	enrollment, err := client.StartMachineEnrollmentIn(ctx, newIdempotencyKey(), workspace)
	var refused *api.APIError
	if errors.As(err, &refused) && refused.Code == "workspace_forbidden" && workspace != "personal" {
		if _, err = fmt.Fprintf(c.ErrWriter, "You can no longer add computers to %s; adding this one to Personal instead.\n", workspace); err != nil {
			return err
		}
		workspace = "personal"
		enrollment, err = client.StartMachineEnrollmentIn(ctx, newIdempotencyKey(), workspace)
	}
	if err != nil {
		return browserLoginFailure{message: "Signed in as " + account + ", but this computer was removed from the account and could not be added again: " + err.Error(), cause: err}
	}
	resume := *state
	resume.PreviousSessionID = "" // the wipe removes that session; completing the sign-in must not expect it
	resume.Enrollment = &config.LoginEnrollment{BootstrapToken: enrollment.BootstrapToken, WorkspaceID: workspace, ExpiresAt: enrollment.ExpiresAt, AccountID: approvedBy}
	return &machineRemovedError{account: account, resume: resume}
}

// signInStillAccepted reports whether the saved sign-in can be read and the server has not rejected it.
// A network failure is not a rejection: the sign-in is kept. A rejected expired access token asks for a
// new approval too, which pb login then does (user decision 12-07).
func signInStillAccepted(ctx context.Context, store config.ProfileStore, issuer string) bool {
	credential, err := store.CredentialFor(issuer)
	if err != nil {
		return false
	}
	_, err = api.New(issuer, credential, authDependenciesOf(ctx).httpClient()).Me(ctx)
	return !errors.Is(err, api.ErrUnauthenticated)
}

// privilegedCleanupOnly reports a reset whose only failures are steps that need administrator rights this session does
// not have (each such step's own error says so), plus the user-state step the gate then skipped. A daemon that could
// not be stopped, for whatever reason, keeps the strict gate: it could restart and pick up the new sign-in.
func privilegedCleanupOnly(err error) bool {
	failures := uninstallStepFailures(err)
	if len(failures) == 0 {
		return false
	}
	for _, failure := range failures {
		switch failure.name {
		case "remove user Paperboat state":
			if !errors.Is(failure.err, errFreshResetStateRetained) {
				return false
			}
		case uninstallSystemRuntimeStep:
			// The root-owned runtime: sudo refused (macOS, Linux) or the Windows administrator prompt refused or unavailable.
			var runtimeAdmin *hostruntimecmd.AdministratorRequiredError
			if !errors.As(failure.err, &runtimeAdmin) && !errors.Is(failure.err, elevation.ErrElevationDenied) && !errors.Is(failure.err, elevation.ErrElevationUnavailable) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// uninstallStepFailures lists the named step failures inside a cleanup error (a bounded walk of joins and wraps).
func uninstallStepFailures(err error) []uninstallStepFailure {
	var found []uninstallStepFailure
	remaining := []error{err}
	for count := 0; len(remaining) > 0 && count < 64; count++ {
		current := remaining[0]
		remaining = remaining[1:]
		if current == nil {
			continue
		}
		if failure, ok := current.(uninstallStepFailure); ok {
			found = append(found, failure)
			continue
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			remaining = append(remaining, joined.Unwrap()...)
		} else if next := errors.Unwrap(current); next != nil {
			remaining = append(remaining, next)
		}
	}
	return found
}

// leftSystemServiceLine names the one command that replaces the old system service a re-add or re-pair could not
// remove or reinstall: the command the user ran, again, from a session where administrator rights can be granted (never
// a root sign-in).
func leftSystemServiceLine(goos, rerun string) string {
	if goos == "windows" {
		return "Paperboat left its old system service in place (replacing it needs administrator rights). Run " + rerun + " again and approve the Windows administrator prompt to replace it."
	}
	return "Paperboat left its old system service in place (replacing it needs administrator rights). Run " + rerun + " again in a terminal where sudo can ask for your password to replace it."
}

// freshReinstallFatal reports a reinstall failure that stops pb login --fresh. A container account that cannot write
// the system command directory (non-root, no sudo) keeps running its verified pb where it is, as pairing does, so that
// failure does not stop the sign-in.
func freshReinstallFatal(replacesRecord bool, err error) bool {
	return replacesRecord && !errors.Is(err, hostruntimecmd.ErrSystemCommandNotWritable)
}
