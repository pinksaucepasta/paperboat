//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

var paperboatServiceRecovery = []mgr.RecoveryAction{
	{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
	{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	{Type: mgr.NoAction, Delay: 0},
}

// ServiceRecoveryActions returns the exact SCM recovery policy owned by the
// Paperboat OpenSSH service. Update activation must preserve this policy when
// it changes only the service executable target.
func ServiceRecoveryActions() []mgr.RecoveryAction {
	return append([]mgr.RecoveryAction(nil), paperboatServiceRecovery...)
}

func InstallService(ctx context.Context, serviceName, serviceExecutable, sshdPath, configPath, ownerSID string) error {
	if ctx == nil || serviceName == "" || !filepath.IsAbs(serviceExecutable) || !filepath.IsAbs(sshdPath) || !filepath.IsAbs(configPath) {
		return ErrInvalidConfig
	}
	if _, err := validatedServiceQueryOwner(serviceName, ownerSID); err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(serviceName)
	arguments := serviceArguments()
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		service, err = manager.CreateService(serviceName, serviceExecutable, mgr.Config{
			DisplayName: "Paperboat OpenSSH Server", Description: "Loopback-only OpenSSH endpoint managed by Paperboat",
			StartType: mgr.StartAutomatic, ErrorControl: mgr.ErrorNormal, ServiceStartName: "LocalSystem",
			SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED,
		}, arguments...)
	} else if err == nil {
		current, configErr := service.Config()
		if configErr != nil {
			service.Close()
			return configErr
		}
		// Setup refused any other image before writing (refuseForeignService); this guards every other caller.
		if !ownedServiceImage(current.BinaryPathName, current.ServiceStartName, serviceExecutable) {
			service.Close()
			return ErrServiceOwnership
		}
		current.StartType = mgr.StartAutomatic
		current.ErrorControl = mgr.ErrorNormal
		current.SidType = windows.SERVICE_SID_TYPE_UNRESTRICTED
		err = service.UpdateConfig(current)
	}
	if err != nil {
		return err
	}
	defer service.Close()
	if err := service.SetRecoveryActions(paperboatServiceRecovery, hostservice.WindowsRecoveryResetSeconds); err != nil {
		return err
	}
	if err := service.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return err
	}
	installed, err := service.Config()
	if err != nil || !ownedServiceImage(installed.BinaryPathName, installed.ServiceStartName, serviceExecutable) || installed.StartType != mgr.StartAutomatic && installed.StartType != mgr.StartDisabled || installed.ErrorControl != mgr.ErrorNormal || installed.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED {
		return errors.Join(ErrServiceOwnership, err)
	}
	if err := grantServiceOwnerQuery(service.Handle, serviceName, ownerSID); err != nil {
		return err
	}
	if err := service.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return err
	}
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		status, queryErr := service.Query()
		if queryErr != nil {
			return queryErr
		}
		if status.State == svc.Running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return context.DeadlineExceeded
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func waitForServiceState(ctx context.Context, service *mgr.Service, wanted svc.State, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		status, err := service.Query()
		if err != nil {
			return err
		}
		if status.State == wanted {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return context.DeadlineExceeded
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ownedServiceImage is the one test of whether a PaperboatSshd registration is Paperboat's: the slot pb.exe
// (serviceExecutable, exactly as InstallService registers it) with the exact shim arguments, run as LocalSystem. An
// older pb at the slot passes, since pb update replaces the slot in place; any other path, argument or account does not.
func ownedServiceImage(command, account, serviceExecutable string) bool {
	arguments, err := windows.DecomposeCommandLine(command)
	return err == nil && len(arguments) > 0 && strings.EqualFold(arguments[0], filepath.Clean(serviceExecutable)) &&
		slices.Equal(arguments[1:], serviceArguments()) && strings.EqualFold(account, "LocalSystem")
}

// RemoveServiceOwned stops and deletes only a PaperboatSshd registration whose
// command still points at Paperboat's dedicated binaries and state. A service
// merely named PaperboatSshd is never sufficient ownership evidence.
func RemoveServiceOwned(ctx context.Context, config Config) error {
	if err := validate(config); err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(config.ServiceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer service.Close()
	current, err := service.Config()
	if err != nil {
		return err
	}
	serviceExecutable, err := paperboatServiceExecutable(config.ServiceExecutable)
	if err != nil {
		return err
	}
	if !ownedServiceImage(current.BinaryPathName, current.ServiceStartName, serviceExecutable) {
		return ErrServiceOwnership
	}
	status, queryErr := service.Query()
	if queryErr != nil {
		return queryErr
	}
	if status.State != svc.Stopped {
		if _, err := service.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return err
		}
		if ctx == nil {
			ctx = context.Background()
		}
		if err := waitForServiceState(ctx, service, svc.Stopped, 30*time.Second); err != nil {
			return err
		}
	}
	return service.Delete()
}
