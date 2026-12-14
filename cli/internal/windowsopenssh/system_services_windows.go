//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const serviceQueryAccess = windows.SERVICE_QUERY_CONFIG | windows.SERVICE_QUERY_STATUS

// keepServices records each existing service of names; restore puts back what an installer changed. Recording and an
// unchanged restore only query, so they need no administrator (unit tests run unelevated).
func keepServices(names []string) (restore func(context.Context) error, err error) {
	manager, err := connectServiceManager()
	if err != nil {
		return nil, operationFailure("could not read the OpenSSH services before installing the package", ErrInstallFailed, err)
	}
	defer manager.Disconnect()
	kept := map[string]serviceState{}
	for _, name := range names {
		state, exists, err := readServiceState(manager, name)
		if err != nil {
			return nil, operationFailure("could not read the "+name+" service before installing the OpenSSH package", ErrInstallFailed, err)
		}
		if exists {
			kept[name] = state
		}
	}
	return func(ctx context.Context) error {
		var result error
		for name, before := range kept {
			if err := restoreService(ctx, name, before); err != nil {
				result = errors.Join(result, operationFailure("the OpenSSH package changed the "+name+" service and Paperboat could not put it back; check it in services.msc", ErrInstallFailed, err))
			}
		}
		return result
	}, nil
}

func connectServiceManager() (*mgr.Mgr, error) {
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, err
	}
	return &mgr.Mgr{Handle: handle}, nil
}

func openService(manager *mgr.Mgr, name string, access uint32) (*mgr.Service, error) {
	namePointer, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	handle, err := windows.OpenService(manager.Handle, namePointer, access)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: name, Handle: handle}, nil
}

func readServiceState(manager *mgr.Mgr, name string) (serviceState, bool, error) {
	service, err := openService(manager, name, serviceQueryAccess)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return serviceState{}, false, nil
	}
	if err != nil {
		return serviceState{}, false, err
	}
	defer service.Close()
	config, err := service.Config()
	if err != nil {
		return serviceState{}, false, err
	}
	status, err := service.Query()
	if err != nil {
		return serviceState{}, false, err
	}
	return serviceState{Image: config.BinaryPathName, StartType: config.StartType, DelayedAutoStart: config.DelayedAutoStart, Running: status.State == svc.Running}, true, nil
}

func restoreService(ctx context.Context, name string, before serviceState) error {
	manager, err := connectServiceManager()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	current, exists, err := readServiceState(manager, name)
	if err != nil {
		return err
	}
	if !exists {
		return windows.ERROR_SERVICE_DOES_NOT_EXIST
	}
	update, stop, start := serviceRestorePlan(before, current)
	if !update && !stop && !start {
		return nil
	}
	service, err := openService(manager, name, serviceQueryAccess|windows.SERVICE_CHANGE_CONFIG|windows.SERVICE_START|windows.SERVICE_STOP)
	if err != nil {
		return err
	}
	defer service.Close()
	if update {
		config, err := service.Config()
		if err != nil {
			return err
		}
		config.BinaryPathName, config.StartType, config.DelayedAutoStart = before.Image, before.StartType, before.DelayedAutoStart
		if err := service.UpdateConfig(config); err != nil {
			return err
		}
	}
	if stop {
		if _, err := service.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return err
		}
		if err := waitForServiceState(ctx, service, svc.Stopped, 30*time.Second); err != nil {
			return err
		}
	}
	if start {
		if err := service.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return err
		}
		return waitForServiceState(ctx, service, svc.Running, 30*time.Second)
	}
	return nil
}
