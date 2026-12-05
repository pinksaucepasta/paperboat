//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/diskspace"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// A standard user needs the Windows administrator prompt, which a non-interactive logon (scheduled task, service) cannot show.
const nonInteractiveInstallRefusal = "installing the supplied Paperboat executable needs administrator access, and this session cannot show the Windows approval prompt; run `pb install` from a signed-in desktop session and approve it"

var consentPromptAvailable = func() bool { return elevation.IsCurrentProcessElevated() || elevation.ConsentPromptAvailable() }

// InstallRunningBinary stages caller-supplied bytes into Windows' fixed,
// per-user machine-wide slot. Account enrollment remains a separate action.
func InstallRunningBinary(ctx context.Context, sourcePath string, source installsource.Source, installDir, controlURL string) (string, error) {
	return installUpdateSource(ctx, sourcePath, source, "", false, installDir, false, controlURL)
}
func InstallUpdateSource(ctx context.Context, sourcePath string, source installsource.Source, bundlePath string, force bool, installDir, controlURL string) (string, error) {
	return installUpdateSource(ctx, sourcePath, source, bundlePath, force, installDir, true, controlURL)
}
func installUpdateSource(ctx context.Context, sourcePath string, source installsource.Source, bundlePath string, force bool, installDir string, explicitUpdate bool, controlURL string) (installedPath string, resultErr error) {
	if !consentPromptAvailable() {
		return "", runtimeFailure(nonInteractiveInstallRefusal)
	}
	if ctx == nil || bundlePath == "" && (!filepath.IsAbs(sourcePath) || filepath.Clean(sourcePath) != sourcePath) || installDir != "" {
		return "", errors.New("invalid Windows installation source")
	}
	if bundlePath == "" {
		if explicitUpdate {
			source.Distribution = installsource.Custom
			source.AutomaticUpdates = false
		}
		if err := source.Validate(); err != nil || source.Platform != "windows" || source.Architecture != runtime.GOARCH {
			return "", runtimeFailure("invalid Windows installation source identity", err)
		}
		if err := source.Verify(sourcePath); err != nil {
			return "", runtimeFailure("Windows installation failed while verifying the executable", err)
		}
	}
	account, err := user.Current()
	if err != nil || account.Username == "" {
		return "", runtimeFailure("could not resolve Windows installation owner", err)
	}
	sid, err := currentBootstrapSID()
	if err != nil {
		return "", runtimeFailure("Windows installation failed while resolving the installing account", err)
	}
	instance, err := hostinstall.WindowsInstanceForSID(sid)
	if err != nil {
		return "", runtimeFailure("Windows installation failed while resolving the installing account", err)
	}
	layout, err := hostinstall.WindowsLayoutForInstance(instance)
	if err != nil {
		return "", runtimeFailure("Windows installation failed while locating the installation directories", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", runtimeFailure("Windows installation failed while locating the user profile", err)
	}
	stateRoot, err := helperconfig.DefaultStateRoot(os.Getenv)
	if err != nil {
		return "", runtimeFailure("Windows installation failed while locating the user state directory", err)
	}
	client, err := clientconfig.Load("")
	if err != nil {
		return "", runtimeFailure("Windows installation failed while reading the Paperboat configuration", err)
	}
	request := hostinstall.Request{Schema: hostinstall.SchemaV1, Platform: "windows", User: windowsAccountName(account.Username), Group: "Paperboat", OwnerSID: sid, Executable: sourcePath, Source: source, StateRoot: stateRoot, WorkspaceRoot: home, ControlURL: firstNonEmpty(controlURL, client.ServerURL), EnrollmentPending: true, UpdateBundle: bundlePath, Force: force, SuppliedUpdate: explicitUpdate}
	action := elevation.ActionInstall
	if existing, loadErr := hostinstall.LoadWindowsRuntimeConfigForInstance(instance); loadErr == nil {
		if existing.Committed && existing.Source == source &&
			(windowsHostdAnswers(ctx, existing) || hostinstall.WindowsHostdParked(existing.StateRoot)) &&
			alreadyCurrent(ctx, source, force, bundlePath, controlURL, existing.ControlURL) {
			return layout.Binary, nil
		}
		if !existing.EnrollmentPending {
			request = requestOverInstalled(request, existing, source, home, controlURL)
			action = elevation.ActionInstallCommit
		}
	} else if !runtimeCausesOnly(loadErr, os.ErrNotExist, hostinstall.ErrNotInstalled) {
		return "", runtimeFailure("Windows installation failed while reading the installed Paperboat configuration; if this build cannot read it, run `pb uninstall` and install again", loadErr)
	}
	installerExecutable, err := os.Executable()
	if err != nil {
		return "", runtimeFailure("Windows installation failed while locating the installer executable", err)
	}
	elevatedPath, cleanup, err := stageWindowsElevationExecutable(installerExecutable)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := cleanup(); err != nil {
			resultErr = withCleanup("installation finished or failed, but removing its temporary executable failed", resultErr, err)
		}
	}()
	if err := runElevatedStep(ctx, os.Stderr, "Installing Paperboat's system services...", action, request, elevatedPath); err != nil {
		if remote, ok := err.(*elevation.RemoteError); ok {
			switch remote.Code {
			case "maintenance_busy":
				return "", hostdproto.ErrMaintenanceBusy
			case "update_verification_failed":
				return "", hostinstall.ErrUpdateVerificationFailed
			case "legacy_carrier_running":
				return "", hostinstall.ErrLegacyCarrierRunning
			case "insufficient_disk_space":
				return "", hostinstall.ErrInsufficientSpace
			case "update_not_ready":
				return "", hostinstall.NotReadyFromMessage(remote.Message)
			case "rollback_incomplete":
				return "", runtimeFailure(rollbackIncompleteMessage, service.ErrLifecycleRollbackIncomplete, remote)
			}
		}
		if diskspace.IsFull(err) {
			// The helper could not be staged (its protected copy, or the bridge files): nothing was installed.
			return "", hostinstall.ErrInsufficientSpace
		}
		return "", runtimeFailure(elevatedInstallFailureMessage(err), err)
	}
	return layout.Binary, nil
}

// elevatedInstallFailureMessage names the administrator step an elevated install ended in. A step that failed names
// itself through its RemoteError code; one that timed out carries the step in the helper's message (the elevated
// side reports the named step even when its deadline expired), and the caller says what to do.
func elevatedInstallFailureMessage(err error) string {
	var remote *elevation.RemoteError
	if errors.As(err, &remote) {
		if message := elevation.RuntimeInstallFailureMessage(remote.Code); message != "" {
			return strings.TrimSuffix(message, ".")
		}
	}
	if errors.Is(err, elevation.ErrElevationTimedOut) {
		detail := strings.TrimSpace(strings.TrimPrefix(err.Error(), elevation.ErrElevationTimedOut.Error()+":"))
		return "Windows installation timed out in the administrator step (" + detail + ")"
	}
	return "Windows installation failed in the administrator step"
}

const (
	elevationExecutablePattern = ".pb-elevated-*.exe"
	// A copy older than this belongs to an installer that was killed (or whose helper outlived it): no live
	// installation takes this long to start its helper.
	staleElevationExecutableAge = time.Hour
	// A helper that was canceled or timed out is still exiting when the installer returns, and Windows refuses to
	// delete an image that is running: the removal waits for it, within this bound.
	elevationExecutableRemoveAttempts = 20
	elevationExecutableRemoveWait     = 500 * time.Millisecond
)

// sweepStaleElevationExecutables deletes the elevation-helper copies an earlier installer left in dir. A copy that
// is still running, or is too young to be stale, stays (the removal of a running image fails and is ignored).
func sweepStaleElevationExecutables(dir string, now time.Time) {
	matches, err := filepath.Glob(filepath.Join(dir, elevationExecutablePattern))
	if err != nil {
		return
	}
	for _, path := range matches {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > staleElevationExecutableAge {
			_ = os.Remove(path)
		}
	}
}

// removeElevationExecutable deletes path, retrying while its helper is still exiting. A copy that stays is swept by
// the next installation.
func removeElevationExecutable(path string) error {
	var err error
	for attempt := 0; attempt < elevationExecutableRemoveAttempts; attempt++ {
		if err = os.Remove(path); err == nil || runtimeCausesOnly(err, os.ErrNotExist) {
			return nil
		}
		//paperboat:allow-source-policy sleep owner=hostruntime-install reason=bounded-exiting-helper-delete-retry
		time.Sleep(elevationExecutableRemoveWait)
	}
	return err
}

func stageWindowsElevationExecutable(sourcePath string) (string, func() error, error) {
	sweepStaleElevationExecutables(os.TempDir(), time.Now())
	//paperboat:allow-source-policy atomic-replacement owner=hostruntime-install reason=staged-elevation-execution-copy
	temporary, err := os.CreateTemp("", elevationExecutablePattern)
	if err != nil {
		return "", func() error { return nil }, runtimeFailure("creating the elevation executable failed", err)
	}
	path := temporary.Name()
	cleanup := func() error { return removeElevationExecutable(path) }
	source, err := os.Open(sourcePath)
	if err != nil {
		return "", func() error { return nil }, runtimeFailure("opening the elevation source failed", err, temporary.Close(), cleanup())
	}
	_, copyErr := io.Copy(temporary, source)
	if diskspace.IsFull(copyErr) {
		// The helper copy is the first write of an update to the system disk: say so, the install is untouched.
		return "", func() error { return nil }, withCleanup("copying or cleaning the elevation executable failed", hostinstall.ErrInsufficientSpace, source.Close(), temporary.Close(), cleanup())
	}
	resultErr := runtimeFailureIfAny("copying the elevation executable failed", copyErr, source.Close(), temporary.Close())
	if resultErr != nil {
		return "", func() error { return nil }, withCleanup("copying or cleaning the elevation executable failed", resultErr, cleanup())
	}
	return path, cleanup, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// requestOverInstalled is an install over an enrolled installation: it keeps the installed state and settings. The update
// target describes the supplied build, not the installed one: a dev (Custom) install stored none, and an Official build
// installed over it failed "artifact descriptor: pb TUF target descriptor is invalid".
func requestOverInstalled(request hostinstall.Request, existing hostinstall.WindowsRuntimeConfig, source installsource.Source, home, controlURL string) hostinstall.Request {
	request.Artifact = hostinstall.InstallationTarget(source)
	request.Home = home
	request.Path = os.Getenv("PATH")
	request.StateRoot = existing.StateRoot
	request.WorkspaceRoot = existing.Workspace
	request.ControlURL = firstNonEmpty(controlURL, existing.ControlURL)
	request.UserMachineID = existing.MachineID
	request.Shell = filepath.Join(os.Getenv("WINDIR"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	request.HelperListenAddress = existing.ListenAddress
	request.EnrollmentPending = existing.EnrollmentPending
	return request
}

// windowsHostdAnswers: the installed hostd serves its health endpoint on the installed version (what
// hostinstall.EnsureCommittedWindowsHostdReady waits for after an install; no administrator needed).
func windowsHostdAnswers(ctx context.Context, existing hostinstall.WindowsRuntimeConfig) bool {
	probe, err := service.NewHTTPVersionReadinessProbe("http://"+existing.ListenAddress+"/healthz", existing.Source.Version)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return probe(ctx) == nil
}
