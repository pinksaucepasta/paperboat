//go:build windows

package hostruntimecmd

// Windows entry points of the old multi-service runtime (PaperboatHostd, PaperboatLocalDaemon, PaperboatUpdated,
// the update activator, carrier and session-owner services) are deleted by P6. The one service is paperboatd
// (paperboatd_windows.go); its children are `daemon __host` and `daemon __sessions` (P3).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

var errRemovedWindowsRuntime = errors.New("this part of the old Windows runtime was removed; Paperboat runs as one service (paperboatd)")

func runHostd(context.Context, []string, io.Writer) error { return errRemovedWindowsRuntime }
func runSessionOwner(context.Context, []string, io.Writer, io.Writer) error {
	return errRemovedWindowsRuntime
}
func runCarrier(context.Context, []string, io.Writer, io.Writer) error {
	return errRemovedWindowsRuntime
}
func runWorker(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
	return errRemovedWindowsRuntime
}
func runUpdated(context.Context, []string, io.Writer, io.Writer) error {
	return errRemovedWindowsRuntime
}
func runProduction(context.Context, io.Writer) error { return errRemovedWindowsRuntime }
func executeLocalDaemonService(ctx context.Context, _ []string, _ io.Writer, stderr io.Writer) int {
	return finishRuntimeCommand(ctx, "daemon", stderr, errRemovedWindowsRuntime, 1)
}

// runServiceCommand was the elevated side of the old install/repair requests.
// TODO(l9-p6): the elevated pairing/install request calls hostinstall.InstallService (wired with P4's escalation).
func runServiceCommand(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
	return errRemovedWindowsRuntime
}

// runBootstrap is Windows pairing. TODO(l9-p6): rebuild on the one-service install (hostinstall.InstallService, the
// enrollment credential to the host child on stdin, amendment A4); the old flow installed the deleted services.
func runBootstrap(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
	return errRemovedWindowsRuntime
}

// runPurgeCommand removes Paperboat from this computer (elevated): the one-service uninstall.
func runPurgeCommand(ctx context.Context, args []string, _ io.Reader, _, stderr io.Writer) error {
	if len(args) != 0 {
		return runtimeFailure("purge does not accept arguments")
	}
	return hostinstall.Uninstall(ctx)
}

// runDoctor prints paperboatd's status. TODO(l9-p6): the full Windows doctor checks on the one-service layout.
func runDoctor(ctx context.Context, _ []string, stdout, _ io.Writer) error {
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	var status adminapi.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Paperboat %s for %s: online=%t host_running=%t host_ready=%t sessions=%t\n", status.Version, status.LoginUser, status.Online, status.HostRunning, status.HostReady, status.Sessions)
	return err
}

// stageWindowsElevationExecutable copies pb.exe to a temporary file so the elevated copy can run while the original
// image is replaced.
func stageWindowsElevationExecutable(sourcePath string) (string, func() error, error) {
	//paperboat:allow-source-policy atomic-replacement owner=hostruntime-install reason=staged-elevation-execution-copy
	temporary, err := os.CreateTemp("", "pb-elevation-*.exe")
	if err != nil {
		return "", func() error { return nil }, err
	}
	path := temporary.Name()
	cleanup := func() error { return os.Remove(path) }
	source, err := os.Open(sourcePath)
	if err != nil {
		return "", func() error { return nil }, errors.Join(err, temporary.Close(), cleanup())
	}
	_, copyErr := io.Copy(temporary, source)
	if err := errors.Join(copyErr, source.Close(), temporary.Close()); err != nil {
		return "", func() error { return nil }, errors.Join(err, cleanup())
	}
	return path, cleanup, nil
}

func currentBootstrapSID() (string, error) {
	token := windows.GetCurrentThreadEffectiveToken()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return "", runtimeFailure("could not resolve the Windows account", err)
	}
	return user.User.Sid.String(), nil
}

// ExecuteHostService was the PaperboatHost service (deleted; its keep-awake and SSH-key duties are in paperboatd).
func ExecuteHostService(ctx context.Context, _ []string, stderr io.Writer) int {
	return finishRuntimeCommand(ctx, "daemon", stderr, errRemovedWindowsRuntime, 1)
}

// Bridges for cmd/pb (P4's area) until it calls the admin pipe and hostinstall.InstallService. TODO(l9-p4).

const RecipeNeedsRootMessage = `Installing needs an administrator PowerShell. Start PowerShell with "Run as administrator" (or connect over SSH as an administrator) and run the command again. Recipe installs never show an approval prompt, so they never hang a CI job.`

func RecipeInstallPreflight(context.Context) error { return nil }

// EnrolledInstallation reports whether Paperboat is installed (the install record exists).
func EnrolledInstallation() (bool, error) {
	_, err := statedir.ReadInstall()
	if errors.Is(err, statedir.ErrNotInstalled) {
		return false, nil
	}
	return err == nil, err
}

// RepairManagedHost asks paperboatd to repair (adminapi repair).
func RepairManagedHost(ctx context.Context) error {
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpRepair})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	return nil
}

func InstallRunningBinary(context.Context, string, installsource.Source, string) (string, error) {
	return "", errRemovedWindowsRuntime
}

func InstallUpdateSource(context.Context, string, installsource.Source, string, bool, string) (string, error) {
	return "", errRemovedWindowsRuntime
}

func InheritedInstallServer() (string, bool) {
	install, err := statedir.ReadInstall()
	if err != nil || install.ControlURL == "" {
		return "", false
	}
	return install.ControlURL, true
}
