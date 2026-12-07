//go:build windows

package localdaemon

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"golang.org/x/sys/windows"
)

// runElevatedDaemonService runs one daemon service action as administrator through the
// elevation bridge: one UAC prompt, none in a terminal that is already elevated.
var runElevatedDaemonService = func(ctx context.Context, executable, action string) error {
	return elevation.RunRuntimeService(ctx, executable, action, nil)
}

// consentPromptAvailable is false in a session that cannot show the UAC prompt (a service or scheduled task): the
// elevation would wait for an answer nobody can give.
var consentPromptAvailable = func() bool { return elevation.IsCurrentProcessElevated() || elevation.ConsentPromptAvailable() }

const noPromptReason = "This needs administrator rights, and this session cannot show the Windows approval prompt. Run the command from an administrator terminal."

// runDaemonServiceAsAdministrator is the one path every service action takes once the service manager has
// refused this terminal's token. A prompt that was declined, or that Windows could not show, becomes the
// typed AdministratorRequiredError instead of an opaque failure.
func runDaemonServiceAsAdministrator(ctx context.Context, executable, action string) error {
	if !consentPromptAvailable() {
		return &AdministratorRequiredError{Cause: elevation.ErrElevationUnavailable, Reason: noPromptReason}
	}
	err := runElevatedDaemonService(ctx, executable, action)
	switch {
	case errors.Is(err, elevation.ErrElevationRestrictedJob):
		return &AdministratorRequiredError{Cause: err, Reason: elevation.ErrElevationRestrictedJob.Error()}
	case errors.Is(err, elevation.ErrElevationDenied), errors.Is(err, elevation.ErrElevationUnavailable):
		return &AdministratorRequiredError{Cause: err}
	}
	return err
}

// elevateIfDenied runs action as administrator when err is the service manager refusing this terminal.
func elevateIfDenied(ctx context.Context, executable, action string, err error) error {
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return runDaemonServiceAsAdministrator(ctx, executable, action)
	}
	return err
}

// CreateSystemService is pb service install: it starts the account's SCM service and
// registers it first when it is missing. Only this command registers it; a command that
// merely finds no daemon (InstallSystemService) never asks for administrator rights.
func CreateSystemService(ctx context.Context, executable, configPath, serverURL string) error {
	err := installWindowsCurrentUserService(ctx, executable, configPath, serverURL)
	// Registering an SCM service needs administrator rights, and so does opening the
	// service manager from a terminal that is not elevated.
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return runDaemonServiceAsAdministrator(ctx, executable, elevation.ActionDaemonInstall)
	}
	return err
}

// UninstallSystemService is pb service uninstall: it stops and removes only the
// account's local daemon service. Removing one that is already gone succeeds.
func UninstallSystemService(ctx context.Context, executable string) error {
	if ctx == nil || !validWindowsExecutable(executable) {
		return ErrInvalidInventoryConfig
	}
	return runDaemonServiceAsAdministrator(ctx, executable, elevation.ActionDaemonRemove)
}

// RemoveSystemService stops and removes the account's daemon for pb uninstall and a fresh reset,
// asking for administrator rights only when the service manager refuses this terminal.
func RemoveSystemService(ctx context.Context, executable string) error {
	return elevateIfDenied(ctx, executable, elevation.ActionDaemonRemove, removeWindowsCurrentUserService(ctx, executable))
}

func InspectSystemService(context.Context, string) (ServiceState, error) {
	owner, err := currentWindowsServiceSID()
	if err != nil {
		return ServiceState{}, err
	}
	installed, err := windowsOwnerServiceInstalled(owner)
	if err != nil || !installed {
		return ServiceState{Installed: installed}, err
	}
	running, err := WindowsLocalDaemonServiceRunning(owner)
	return ServiceState{Installed: true, Running: running}, err
}

func StartSystemService(ctx context.Context, executable string) error {
	return elevateIfDenied(ctx, executable, elevation.ActionDaemonStart, startCurrentUserService(ctx))
}

func startCurrentUserService(ctx context.Context) error {
	owner, err := currentWindowsServiceSID()
	if err != nil {
		return err
	}
	installed, err := windowsOwnerServiceInstalled(owner)
	if err != nil {
		return err
	}
	if !installed {
		return ErrServiceNotInstalled
	}
	return invokeWindowsOwnerServiceStart(ctx, owner)
}

var stopCurrentUserDaemon = stopCurrentUserService

func StopSystemService(ctx context.Context, executable string) error {
	return elevateIfDenied(ctx, executable, elevation.ActionDaemonStop, stopCurrentUserDaemon(ctx))
}

func stopCurrentUserService(ctx context.Context) error {
	owner, err := CurrentUserSID()
	if err != nil {
		return err
	}
	paths, err := CurrentUserPaths()
	if err != nil {
		return err
	}
	return StopWindowsOwnerService(ctx, paths.LockPath, owner)
}

// UninstallKeepsSystemService is false on Windows: uninstall removes the service (elevating as needed).
func UninstallKeepsSystemService() bool { return false }
