//go:build windows

package main

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// Windows has no managed SSH source addresses to check (it routes all of 127/8); it checks the sshd service.
func doctorSSHSourceProbes() []doctorpkg.Probe {
	return []doctorpkg.Probe{{Code: "managed_ssh", Run: windowsManagedSSHCheck}}
}

// managedSSHInstallWarnings names a managed sshd that is not running after install or pair, which the OpenSSH step
// (hostinstall.prepareWindowsSSHWithinAttempts) does not cover: the service can stop after it was prepared.
func managedSSHInstallWarnings() []string {
	return managedSSHInstallWarning(windowsManagedSSHCheck(context.Background()))
}

// managedSSHRunning: PaperboatSshd passes pb doctor's managed_ssh check (running, or not needed before enrollment).
func managedSSHRunning(ctx context.Context) bool {
	return windowsManagedSSHCheck(ctx).Status == doctorpkg.StatusPass
}

// windowsManagedSSHCheck queries the installed runtime's own sshd generation, PaperboatSshd-<sha[:32]>
// (the one its worker serves, production_platform_windows.go), so a retained older generation cannot hide it.
func windowsManagedSSHCheck(ctx context.Context) doctorpkg.Check {
	if _, err := statedir.ReadInstall(); errors.Is(err, statedir.ErrNotInstalled) {
		return doctorManagedSSHCheck(false, nil, "")
	} else if err != nil {
		return doctorManagedSSHCheck(true, errors.Join(errors.New("read the install record"), err), "")
	}
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return doctorManagedSSHCheck(true, nil, "unavailable")
	}
	manager := &mgr.Mgr{Handle: handle}
	defer manager.Disconnect()
	state := windowsServiceState(manager, windowsopenssh.ServiceName)
	return doctorManagedSSHCheck(true, nil, state)
}

// windowsServiceState is not_installed, installed_inactive, active, invalid or unavailable for serviceName,
// queried with read-only rights.
func windowsServiceState(manager *mgr.Mgr, serviceName string) string {
	name, err := windows.UTF16PtrFromString(serviceName)
	if err != nil {
		return "invalid"
	}
	serviceHandle, err := windows.OpenService(manager.Handle, name, windows.SERVICE_QUERY_STATUS)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return "not_installed"
	}
	if err != nil {
		return "unavailable"
	}
	configService := &mgr.Service{Name: serviceName, Handle: serviceHandle}
	defer configService.Close()
	status, err := configService.Query()
	if err != nil {
		return "unavailable"
	}
	if status.State == svc.Running {
		return "active"
	}
	return "installed_inactive"
}
