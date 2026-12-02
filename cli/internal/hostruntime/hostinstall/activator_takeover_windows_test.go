//go:build windows

package hostinstall

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// activatorFixtureStopDelay outlasts the 30 s stop wait uninstall had: the real activator restores the updater
// after its activation is canceled before it exits.
const activatorFixtureStopDelay = 35 * time.Second

type activatorFixture struct{}

func (activatorFixture) Execute(_ []string, requests <-chan svc.ChangeRequest, statuses chan<- svc.Status) (bool, uint32) {
	statuses <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop}
	for request := range requests {
		switch request.Cmd {
		case svc.Interrogate:
			statuses <- request.CurrentStatus
		case svc.Stop:
			statuses <- svc.Status{State: svc.StopPending, WaitHint: 60_000}
			time.Sleep(activatorFixtureStopDelay)
			return true, 1 // a failed exit: SCM's recovery actions would restart a declaration still present
		}
	}
	return false, 0
}

// runActivatorFixture is this test binary run by SCM as an update activator holding the transaction.
func runActivatorFixture(instance string) int {
	if err := svc.Run("PaperboatUpdateActivator-"+instance, activatorFixture{}); err != nil {
		return 2
	}
	return 0
}

// G-25 parity: uninstall while the update activator runs takes it over. It must wait for the activator's process to
// exit, retire the journal and leave no declaration SCM could restart, instead of giving up after 30 s and removing
// services under it.
func TestPurgeTakesOverRunningUpdateActivator(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a LocalSystem service")
	}
	if elevated, err := checkAdministrator(); err != nil || !elevated {
		t.Skip("needs an elevated administrator to create a service")
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	instance := "takeover" + hex.EncodeToString(suffix)
	root, err := os.MkdirTemp(os.Getenv("ProgramData"), "PaperboatTakeoverTest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) }) // runs last: after the service and its process are gone
	executable := filepath.Join(root, "versions", "2026.12.02.9", "pb.exe")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(executable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, body, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "PaperboatUpdateActivator-" + instance
	manager, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Disconnect()
	item, err := manager.CreateService(name, executable, mgr.Config{ServiceStartName: "LocalSystem", StartType: mgr.StartManual}, "daemon", "__runtime-activate", "--instance", instance)
	if err != nil {
		t.Fatal(err)
	}
	var pid uint32
	t.Cleanup(func() {
		if pid != 0 {
			if process, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid); err == nil {
				_ = windows.TerminateProcess(process, 1)
				_ = windows.CloseHandle(process)
			}
		}
		if item != nil {
			_ = item.Close()
		}
		if left, err := manager.OpenService(name); err == nil {
			_ = left.Delete()
			_ = left.Close()
		}
		time.Sleep(time.Second)
	})
	if err := item.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: time.Second}}, 60); err != nil {
		t.Fatal(err)
	}
	if err := item.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		t.Fatal(err)
	}
	if err := item.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		status, err := item.Query()
		if err != nil {
			t.Fatal(err)
		}
		if status.State == svc.Running {
			pid = status.ProcessId
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture activator did not start: state %d", status.State)
		}
	}

	journal := filepath.Join(root, "update", "activation", "journal.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// SCM deletes a service only once every handle to it is closed.
	if err := item.Close(); err != nil {
		t.Fatal(err)
	}
	item = nil
	layout := service.Layout{Instance: instance, ReleasesRoot: root, UpdateStateRoot: filepath.Join(root, "update")}
	if err := takeOverWindowsActivation(context.Background(), layout); err != nil {
		t.Fatalf("take over running activator: %v", err)
	}
	if process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid); err == nil {
		state, _ := windows.WaitForSingleObject(process, 0)
		_ = windows.CloseHandle(process)
		if state != windows.WAIT_OBJECT_0 {
			t.Fatalf("activator process %d still runs after the takeover", pid)
		}
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("activation journal survived the takeover: %v", err)
	}
	time.Sleep(3 * time.Second) // past the fixture's 1 s restart action
	again, err := manager.OpenService(name)
	if err == nil {
		status, _ := again.Query()
		again.Close()
		t.Fatalf("activator declaration survived the takeover (state %d)", status.State)
	}
	if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		t.Fatalf("open activator after takeover: %v", err)
	}
}
