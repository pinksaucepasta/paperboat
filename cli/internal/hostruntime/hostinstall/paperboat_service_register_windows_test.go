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

// S10/P1 on Windows: a reinstall over a Paperboat service the owner set to manual or disabled registers it on
// automatic (so it can start) and then puts the owner's start type back; an automatic service reads as 0.
func TestReinstallKeepsTheOwnersWindowsStartType(t *testing.T) {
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
	name := fmt.Sprintf("PaperboatStartTest%d", os.Getpid())
	if err := registerWindowsService(manager, name, executable); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if registered, err := manager.OpenService(name); err == nil {
			_ = registered.Delete()
			_ = registered.Close()
		}
	})
	if got := windowsOwnerStartType(manager, name); got != 0 {
		t.Fatalf("automatic service read as owner start type %d", got)
	}
	for _, owner := range []uint32{mgr.StartManual, mgr.StartDisabled} {
		if err := setWindowsServiceStartType(manager, name, owner); err != nil {
			t.Fatal(err)
		}
		kept := windowsOwnerStartType(manager, name)
		if kept != owner {
			t.Fatalf("owner start type %d read as %d", owner, kept)
		}
		if err := registerWindowsService(manager, name, executable); err != nil {
			t.Fatal(err)
		}
		if err := setWindowsServiceStartType(manager, name, kept); err != nil {
			t.Fatal(err)
		}
		registered, err := manager.OpenService(name)
		if err != nil {
			t.Fatal(err)
		}
		config, err := registered.Config()
		_ = registered.Close()
		if err != nil || config.StartType != owner || config.BinaryPathName != windowsServiceCommandLine(executable) {
			t.Fatalf("after a reinstall: %+v, %v; want start type %d", config, err, owner)
		}
	}
}
