//go:build windows

package main

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Config sync runs inside the host child (P3); there is no PaperboatRuntimeConfig service any more (P6).
// TODO(l9-p4): drop the config-service actions and doctor row from cmd/pb.

func requireSystemService(context.Context) error { return nil }

func manageWindowsConfigService(context.Context, string, bool) (bool, error) { return false, nil }

func windowsConfigServiceStatus() string {
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return "unavailable"
	}
	manager := &mgr.Mgr{Handle: handle}
	defer manager.Disconnect()
	return windowsServiceState(manager, "Paperboat")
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
