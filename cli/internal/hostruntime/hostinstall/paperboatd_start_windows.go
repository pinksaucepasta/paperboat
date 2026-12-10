//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// StartStoppedService starts the Paperboat service when SCM has it stopped and waits until paperboatd answers (pb
// doctor --repair, P-14). A running service is not started again but is waited for; a missing one is
// ErrNotInstalled. It asks SCM only for query and start, which interactive users hold (windowsServiceSDDL), so it
// needs no elevation there; other logons get ErrNotPrivileged.
func StartStoppedService(ctx context.Context) error {
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return fmt.Errorf("opening the Windows service manager: %w", err)
	}
	defer windows.CloseServiceHandle(manager)
	name, err := windows.UTF16PtrFromString(WindowsServiceName)
	if err != nil {
		return err
	}
	handle, err := windows.OpenService(manager, name, windows.SERVICE_QUERY_STATUS|windows.SERVICE_START)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return ErrNotInstalled
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return ErrNotPrivileged // not an interactive logon (an SSH session): an administrator starts it
	}
	if err != nil {
		return fmt.Errorf("opening the %s service: %w", WindowsServiceName, err)
	}
	service := &mgr.Service{Name: WindowsServiceName, Handle: handle}
	defer service.Close()
	status, err := service.Query()
	if err != nil {
		return fmt.Errorf("asking the %s service for its state: %w", WindowsServiceName, err)
	}
	return startAndWait(ctx, status.State, func() error { return service.Start() }, func(ctx context.Context) error {
		return waitServiceAnswers(ctx, windowsReadyTimeout)
	})
}

// startAndWait starts a service SCM has stopped and then waits until paperboatd answers, also when SCM reports it
// running or starting: a running service whose paperboatd restarts (after an update or a crash) has no pipe yet.
func startAndWait(ctx context.Context, state svc.State, start func() error, answers func(context.Context) error) error {
	if state != svc.Running && state != svc.StartPending {
		if err := start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return fmt.Errorf("starting the %s service: %w", WindowsServiceName, err)
		}
	}
	return answers(ctx)
}

// waitServiceAnswers asks paperboatd for its status until it answers: what follows (repair, online) needs only that.
func waitServiceAnswers(ctx context.Context, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		_, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the Paperboat service did not answer within %s; run `pb doctor`: %w", limit, err)
		case <-time.After(time.Second):
		}
	}
}
