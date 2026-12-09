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
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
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

// runPurgeCommand removes Paperboat from this computer: the one-service uninstall, elevated when needed.
func runPurgeCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) != 0 {
		return runtimeFailure("purge does not accept arguments")
	}
	return runServiceCommand(ctx, []string{"purge"}, stdin, stdout, stderr)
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

// ExecuteHostService was the PaperboatHost service (deleted; its keep-awake and SSH-key duties are in paperboatd).
func ExecuteHostService(ctx context.Context, _ []string, stderr io.Writer) int {
	return finishRuntimeCommand(ctx, "daemon", stderr, errRemovedWindowsRuntime, 1)
}

// Bridges for cmd/pb (P4's area) until it calls the admin pipe and hostinstall.InstallService. TODO(l9-p4).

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
