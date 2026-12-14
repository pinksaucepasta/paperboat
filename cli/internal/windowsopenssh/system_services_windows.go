//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unsafe"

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
		state, exists, err := readServiceState(context.Background(), manager, name)
		if err != nil {
			return nil, operationFailure("could not read the "+name+" service before installing the OpenSSH package", ErrInstallFailed, err)
		}
		if exists {
			kept[name] = state
		}
	}
	return func(ctx context.Context) error {
		// A cancelled install must still put sshd back, or it stays stopped; bounded on its own instead.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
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

// readServiceState waits out a pending state (an installer may leave a service starting or stopping), so the plan
// never sends a control the service cannot accept and never mistakes a starting process for a stopped one.
func readServiceState(ctx context.Context, manager *mgr.Mgr, name string) (serviceState, bool, error) {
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
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, err := service.Query()
		if err != nil {
			return serviceState{}, false, err
		}
		if status.State == svc.Running || status.State == svc.Stopped || status.State == svc.Paused {
			return serviceState{Image: config.BinaryPathName, StartType: config.StartType, DelayedAutoStart: config.DelayedAutoStart, Running: status.State != svc.Stopped}, true, nil
		}
		if time.Now().After(deadline) {
			return serviceState{}, false, fmt.Errorf("the %s service stayed in state %d", name, status.State)
		}
		select {
		case <-ctx.Done():
			return serviceState{}, false, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func restoreService(ctx context.Context, name string, before serviceState) error {
	manager, err := connectServiceManager()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	current, exists, err := readServiceState(ctx, manager, name)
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
		image, err := windows.UTF16PtrFromString(before.Image)
		if err != nil {
			return err
		}
		// Only the image and start type: account, password, SID type and names stay as they are.
		if err := windows.ChangeServiceConfig(service.Handle, windows.SERVICE_NO_CHANGE, before.StartType, windows.SERVICE_NO_CHANGE, image, nil, nil, nil, nil, nil, nil); err != nil {
			return err
		}
		delayed := windows.SERVICE_DELAYED_AUTO_START_INFO{}
		if before.DelayedAutoStart {
			delayed.IsDelayedAutoStartUp = 1
		}
		if err := windows.ChangeServiceConfig2(service.Handle, windows.SERVICE_CONFIG_DELAYED_AUTO_START_INFO, (*byte)(unsafe.Pointer(&delayed))); err != nil {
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
