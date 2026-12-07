//go:build windows

package main

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"golang.org/x/sys/windows"
)

// platformUpdateActivating asks SCM, with query-only rights a standard user holds, whether the update
// activator service is running.
func platformUpdateActivating() (bool, error) {
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false, err
	}
	defer windows.CloseServiceHandle(manager)
	handle, err := windows.OpenService(manager, windows.StringToUTF16Ptr(service.WindowsActivatorName), windows.SERVICE_QUERY_STATUS)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseServiceHandle(handle)
	var status windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(handle, &status); err != nil {
		return false, err
	}
	return status.CurrentState != windows.SERVICE_STOPPED, nil
}
