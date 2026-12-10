//go:build windows

package hostinstall

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// M10: the one-service Paperboat service had no service SID and a 24 h recovery reset, so crashes spread over a day
// exhausted the restart ladder. Registered through the installer's own path, SCM reads back an unrestricted service
// SID, automatic (not delayed) start as LocalSystem, the restart ladder with a one-minute reset, restarts on non-crash
// failures, and the DACL.
func TestRegisteredPaperboatServiceReadsBackFromSCM(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Disconnect()
	name := fmt.Sprintf("PaperboatTest%d", os.Getpid())
	if err := registerWindowsService(manager, name, executable); err != nil {
		t.Fatal(err)
	}
	registered, err := manager.OpenService(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = registered.Delete()
		_ = registered.Close()
	})
	config, err := registered.Config()
	if err != nil {
		t.Fatal(err)
	}
	if config.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED || config.StartType != mgr.StartAutomatic || config.DelayedAutoStart ||
		config.ServiceStartName != "LocalSystem" || config.BinaryPathName != windowsServiceCommandLine(executable) {
		t.Fatalf("config = %+v", config)
	}
	actions, err := registered.RecoveryActions()
	if err != nil || !slices.Equal(actions, windowsServiceRecovery()) {
		t.Fatalf("recovery actions = %v, %v", actions, err)
	}
	if reset, err := registered.ResetPeriod(); err != nil || reset != service.WindowsRecoveryResetSeconds {
		t.Fatalf("reset period = %d, %v", reset, err)
	}
	if nonCrash, err := registered.RecoveryActionsOnNonCrashFailures(); err != nil || !nonCrash {
		t.Fatalf("restarts on non-crash failures = %v, %v", nonCrash, err)
	}
	descriptor, err := windows.GetSecurityInfo(registered.Handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	checkPaperboatServiceDACL(t, descriptor)
}
