//go:build windows

package hostruntimecmd

// Windows pairing in the one-service design (CONTRACT P6, AMENDMENT 1 A4): the elevated pb installs the Paperboat
// service and hands it the enrollment token (hostinstall.InstallService writes root\enrollment.json); paperboatd
// gives it to the host child on stdin, and the host child enrolls this machine as the login user
// (`pb daemon bootstrap --enroll-only`). An unelevated pb re-runs itself through UAC (P4's escalation).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

type windowsPairRequest struct {
	ServerURL string
	Token     string
	TokenFile string
}

// windowsEnrollWait bounds the wait for the host child's enrollment after the service started.
const windowsEnrollWait = 5 * time.Minute

// Test seams.
var (
	windowsProcessElevated = elevation.IsCurrentProcessElevated
	windowsRequireAdmin    = adminclient.RequireAdmin
	windowsInstallService  = hostinstall.InstallService
	windowsLoadIdentity    = enrollment.LoadRuntimeIdentity
	windowsAdminCall       = adminapi.Call
)

// windowsInstallRequestFor builds the elevated install request for the account that ran pb. The login user is
// the elevating user itself: UAC keeps the account (an administrator approving for a standard user is refused by
// the SID check in InstallService's caller).
func windowsInstallRequestFor(request windowsPairRequest, account, sid, home string) (hostinstall.InstallRequest, error) {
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
	return hostinstall.InstallRequest{User: account, UserSID: sid, Home: home, ControlURL: strings.TrimRight(controlURL, "/"), EnrollmentCredential: request.Token}, nil
}

func runWindowsPairInstall(ctx context.Context, request windowsPairRequest, stdout, stderr io.Writer) error {
	if !windowsProcessElevated() {
		// The same command again through a UAC prompt; its exit code becomes ours (adminclient.RerunExit).
		fmt.Fprintln(stderr, "Requesting administrator approval to install Paperboat")
		return windowsRequireAdmin(ctx)
	}
	account, err := user.Current()
	if err != nil || account.Username == "" {
		return errors.New("could not resolve the Windows account")
	}
	sid, err := currentBootstrapSID()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return runtimeFailure("could not resolve the Windows home directory", err)
	}
	install, err := windowsInstallRequestFor(request, account.Username, sid, home)
	if err != nil {
		return err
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
	identity, err := waitWindowsEnrolled(ctx, statedir.RuntimeDir(), windowsEnrollWait, time.Second)
	enrolling.end(err == nil)
	if err != nil {
		return err
	}
	if err := bindWindowsMachine(ctx, identity); err != nil {
		return err
	}
	environment := newPairStep(stderr, "Setting up encrypted environment...")
	environment.spin()
	environmentErr := hostruntime.PreparePairEnvironment(ctx, statedir.RuntimeDir(), install.ControlURL, httptransport.Default())
	environment.endPending(environmentErr != nil) // pending ENV is not a pairing failure
	ready := "Paperboat is installed on this computer. It starts again after a reboot."
	if identity.MachineID != "" {
		ready = pairedReadyMessage
	}
	return reportPairEnvironment(stdout, environmentErr, ready)
}

// bindWindowsMachine tells the service which machine this computer enrolled as (an administrator's op, sent from
// this elevated pb): PaperboatSshd then trusts only CA sets the server signed for that machine.
func bindWindowsMachine(ctx context.Context, identity enrollment.RuntimeIdentity) error {
	if identity.InstallationGeneration <= 0 {
		return errors.New("this machine enrolled without an installation generation; run pb pair again")
	}
	args := adminapi.BindMachineArgs{MachineID: identity.MachineID, Generation: uint64(identity.InstallationGeneration)}
	if err := args.Validate(); err != nil {
		return fmt.Errorf("this machine's enrollment is damaged (%v); run pb pair again", err)
	}
	encoded, err := json.Marshal(args)
	if err == nil {
		_, err = windowsAdminCall(ctx, adminapi.Request{Op: adminapi.OpBindMachine, Args: encoded})
	}
	if err != nil {
		return fmt.Errorf("Paperboat enrolled this machine, but the service did not accept it for managed SSH; run pb pair again: %w", err)
	}
	return nil
}

// waitWindowsEnrolled polls the host child's runtime identity until it exists (the host child enrolled) or the wait
// ends. It only reads.
func waitWindowsEnrolled(ctx context.Context, stateRoot string, limit, interval time.Duration) (enrollment.RuntimeIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var last error
	for {
		identity, err := windowsLoadIdentity(stateRoot, time.Now().UTC())
		if err == nil {
			return identity, nil
		}
		last = err
		select {
		case <-ctx.Done():
			return enrollment.RuntimeIdentity{}, fmt.Errorf("Paperboat was installed, but this machine did not finish enrolling within %s. Run pb doctor: %w", limit, last)
		case <-time.After(interval):
		}
	}
}
