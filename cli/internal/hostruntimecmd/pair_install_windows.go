//go:build windows

package hostruntimecmd

// Windows pairing in the one-service design (CONTRACT P6, AMENDMENT 1 A4): the elevated pb installs the Paperboat
// service and hands it the enrollment token (hostinstall.InstallService writes root\enrollment.json); paperboatd
// gives it to the host child on stdin, and the host child enrolls this machine as the login user
// (`pb daemon bootstrap --enroll-only`). An unelevated pb re-runs itself through UAC (P4's escalation).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

type windowsPairRequest struct {
	ServerURL string
	Token     string
	TokenFile string
	// Name is the machine name pb pair --name typed; empty: the host child takes the computer's name.
	Name string
	// Confirm is the administrator's approval of the account managed SSH will trust (pb pair --yes --account).
	Confirm OwnerConfirmation
}

// windowsEnrollWait bounds the wait for the host child's enrollment after the service started.
const windowsEnrollWait = 5 * time.Minute

// Test seams.
var (
	windowsProcessElevated = elevation.IsCurrentProcessElevated
	windowsRequireAdmin    = adminclient.RequireAdmin
	windowsInstallService  = hostinstall.InstallService
	windowsLoadIdentity    = enrollment.LoadRuntimeIdentity
	windowsPairingOwner    = hostruntime.PairingOwner
	windowsParentElevated  = elevation.IsParentProcessElevated
)

// windowsServerAllowed refuses a control URL other than this build's server or the one root's install record already
// names: the URL decides who answers paperboatd's owner checks and signs the CA sets it trusts, and the arguments of
// an elevated pb come from whoever started it.
func windowsServerAllowed(controlURL string) error {
	allowed := []string{buildinfo.DefaultServerURL}
	if record, err := windowsReadInstall(); err == nil {
		allowed = append(allowed, record.ControlURL)
	}
	for _, server := range allowed {
		if server != "" && strings.TrimRight(server, "/") == controlURL {
			return nil
		}
	}
	return fmt.Errorf("pairing refuses the server %s: this Paperboat pairs only with %s or the server it is installed for", controlURL, strings.TrimRight(buildinfo.DefaultServerURL, "/"))
}

// windowsInstallRequestFor builds the elevated install request for the account that ran pb. The login user is
// the elevating user itself: UAC keeps the account (windowsInstallAccount refuses an installation made for another
// account).
// source is this pb's verified digest (installsource.Current): the installer pins and installs only those bytes.
func windowsInstallRequestFor(request windowsPairRequest, account, sid, home string, source installsource.Source) (hostinstall.InstallRequest, error) {
	if request.Token == "" {
		return hostinstall.InstallRequest{}, errors.New("pairing needs an enrollment token: run the command from Add machine again")
	}
	controlURL := strings.TrimSpace(request.ServerURL)
	if controlURL == "" {
		controlURL = buildinfo.DefaultServerURL
	}
	if controlURL == "" {
		return hostinstall.InstallRequest{}, errors.New("pairing needs the Paperboat server URL (--server)")
	}
	return hostinstall.InstallRequest{User: account, UserSID: sid, Home: home, ControlURL: strings.TrimRight(controlURL, "/"), EnrollmentCredential: request.Token,
		MachineName: request.Name, SourceLength: source.Length, SourceSHA256: source.SHA256}, nil
}

// LoginOwnerArguments are the bootstrap flags pb login adds for the account it just signed in as. The person approved
// that sign-in in the browser, so the pairing does not ask them to confirm the same account again: `[y/N]` at a
// console, a refusal naming --yes --account without one (G-03, G-33 Windows, golden 2026-12-17). Only when Confirm
// would honour them: an elevated pb started from an elevated terminal. A UAC re-run keeps the question in its window.
func LoginOwnerArguments(accountID string) []string {
	if accountID == "" || !windowsProcessElevated() || !windowsParentElevated() {
		return nil
	}
	return []string{"--yes", "--account", accountID}
}

func runWindowsPairInstall(ctx context.Context, request windowsPairRequest, stdout, stderr io.Writer) error {
	if !windowsProcessElevated() {
		if request.Confirm.Yes {
			// The re-run's parent is this standard process, so its --yes would be ignored: say so before the prompt.
			return errors.New("pb pair --yes works only in an elevated terminal (Run as administrator); without --yes, confirm the account in the administrator window")
		}
		// The same command again through UAC (adminclient prints the command where no prompt can appear).
		return windowsRequireAdmin(ctx)
	}
	account, sid, home, err := windowsInstallAccount()
	if err != nil {
		return err
	}
	_, source, err := installsource.Current()
	if err != nil {
		return fmt.Errorf("check this pb before installing it: %w", err)
	}
	install, err := windowsInstallRequestFor(request, account, sid, home, source)
	if err != nil {
		return err
	}
	if err := windowsServerAllowed(install.ControlURL); err != nil {
		return err
	}
	// The account the token enrols into (the server's signed statement about these exact bytes, read once) is shown
	// here, in the elevated console, for an administrator to confirm. paperboatd fetches the statement again itself and
	// uses the token only when it names this id and email: nothing this process was told decides whom SYSTEM trusts.
	owner, err := windowsPairingOwner(ctx, install.ControlURL, install.EnrollmentCredential)
	if err != nil {
		return fmt.Errorf("ask the server which account the install command adds this machine to: %w", err)
	}
	request.Confirm.Server, request.Confirm.YesAllowed = install.ControlURL, windowsParentElevated()
	if err := request.Confirm.Confirm(owner.AccountID, owner.Email); err != nil {
		return err
	}
	install.OwnerAccountID, install.OwnerEmail = owner.AccountID, owner.Email
	// A re-pair's old service already runs its hostd: only a receipt from a newer one (after the install restarts the
	// service) shows the new host online, however late the old host's goodbye receipt lands.
	generation, err := hostruntime.WorkerGeneration(statedir.RuntimeDir())
	if err != nil {
		return fmt.Errorf("read this machine's host generation: %w. Run pb doctor", err)
	}
	installing := newPairStep(stderr, "Installing the Paperboat service...")
	installing.spin()
	err = windowsInstallService(ctx, install)
	installing.end(err == nil)
	if err != nil {
		return fmt.Errorf("install Paperboat: %w", err)
	}
	if request.TokenFile != "" {
		if err := bootstrap.ConsumeEnrollmentTokenFile(request.TokenFile); err != nil {
			return fmt.Errorf("consume enrollment token file: %w", err)
		}
	}
	enrolling := newPairStep(stderr, "Enrolling this machine...")
	enrolling.spin()
	identity, err := waitWindowsEnrolled(ctx, statedir.RuntimeDir(), generation, windowsEnrollWait, time.Second)
	enrolling.end(err == nil)
	if err != nil {
		return err
	}
	environment := newPairStep(stderr, "Setting up encrypted environment...")
	environment.spin()
	environmentErr := prepareWindowsPairEnvironment(ctx, statedir.RuntimeDir(), install.ControlURL, install.UserSID)
	environment.endPending(environmentErr != nil) // pending ENV is not a pairing failure
	ready := "Paperboat is installed on this computer. It starts again after a reboot."
	if identity.MachineID != "" {
		ready = pairedReadyMessage
	}
	return reportPairEnvironment(stdout, environmentErr, ready)
}

// waitWindowsEnrolled polls the host child's runtime identity until it exists (the host child enrolled) and, for a
// machine, until the server accepted a runtime observation from a hostd newer than generation, which marks it online
// there; or until the wait ends. It only reads.
func waitWindowsEnrolled(ctx context.Context, stateRoot string, generation uint64, limit, interval time.Duration) (enrollment.RuntimeIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var last error
	enrolled := false
	for {
		identity, err := windowsLoadIdentity(stateRoot, time.Now().UTC())
		if err == nil {
			enrolled = true
			online := identity.MachineID == ""
			if !online {
				online, err = hostruntime.ServerHeartbeatAfter(stateRoot, generation)
			}
			if err == nil && online {
				return identity, nil
			}
		}
		last = err
		select {
		case <-ctx.Done():
			if enrolled {
				return enrollment.RuntimeIdentity{}, fmt.Errorf("this machine enrolled, but the Paperboat server has not seen it online within %s. Check its network and run pb doctor: %w", limit, errors.Join(last, ctx.Err()))
			}
			return enrollment.RuntimeIdentity{}, fmt.Errorf("Paperboat was installed, but this machine did not finish enrolling within %s. Run pb doctor: %w", limit, last)
		case <-time.After(interval):
		}
	}
}

// pairEnvironment is hostruntime.PreparePairEnvironment; a variable for tests.
var pairEnvironment = func(ctx context.Context, stateRoot, controlURL string) error {
	return hostruntime.PreparePairEnvironment(ctx, stateRoot, controlURL, httptransport.Default())
}

// pairAccountSID is this process's account (currentBootstrapSID); a variable for tests.
var pairAccountSID = currentBootstrapSID

// prepareWindowsPairEnvironment runs the ENV setup as the login user (loginSID, the install record's account) without
// its elevation: it writes the machine's identity and ENV custody under user\runtime, which the host child (the login
// user) owns and checks against its own SID. Written by this elevated process, those files were owned by
// Administrators instead (an administrator token's default owner); Unix pair runs it as the user
// (bootstrap_unix.go). The pairing's login user is the session's user (windowsInstallAccount), so when an
// administrator elevated over that person's shoulder this process is another account: it writes nothing and the host
// child, which runs as the login user, sets ENV up instead; nothing is left owned by the wrong account.
func prepareWindowsPairEnvironment(ctx context.Context, stateRoot, controlURL, loginSID string) error {
	current, err := pairAccountSID()
	if err != nil {
		return err
	}
	if !strings.EqualFold(current, loginSID) {
		return fmt.Errorf("the ENV setup is left to the host child: this process runs as %s, not the login user %s", current, loginSID)
	}
	return windowssecurity.WithUnelevatedToken(func() error { return pairEnvironment(ctx, stateRoot, controlURL) })
}
