//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// testServiceHandler is the throwaway service TestFailedReplaceStartsTheStoppedServiceAgain registers: this test
// binary, running only TestHelperRunsAsTheTestService.
type testServiceHandler struct{}

func (testServiceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop}
	for request := range requests {
		switch request.Cmd {
		case svc.Interrogate:
			status <- request.CurrentStatus
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending}
			return false, 0
		}
	}
	return false, 0
}

func TestHelperRunsAsTheTestService(t *testing.T) {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		t.Skip("runs only as the service of TestFailedReplaceStartsTheStoppedServiceAgain")
	}
	_ = svc.Run("", testServiceHandler{}) // an own-process service's name is not checked
}

func waitServiceState(t *testing.T, service *mgr.Service, want svc.State) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if status, err := service.Query(); err == nil && status.State == want {
			return
		}
	}
	t.Fatalf("the service did not reach state %d", want)
}

// An install that stopped the service and then failed to replace pb.exe (a cancelled stop wait, a failed
// MoveFileEx) leaves the old pb.exe in place: the service is started again, also from a stop still pending.
func TestFailedReplaceStartsTheStoppedServiceAgain(t *testing.T) {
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
	service, err := manager.CreateService(name, executable, mgr.Config{StartType: mgr.StartManual, DisplayName: name}, "-test.run=^TestHelperRunsAsTheTestService$")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = service.Control(svc.Stop)
		waitServiceState(t, service, svc.Stopped)
		_ = service.Delete()
		_ = service.Close()
	})
	if err := startWindowsService(context.Background(), manager, name); err != nil {
		t.Fatal(err)
	}
	waitServiceState(t, service, svc.Running)

	// A stop whose wait is cancelled (this service may already have stopped by the first query): reported as having
	// stopped it, so the failed install starts it again, from stop-pending too.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if stopped, err := stopWindowsServiceIfRunning(cancelled, manager, name); !stopped {
		t.Fatalf("cancelled stop: stopped=%v err=%v", stopped, err)
	}
	restartWindowsService(manager, name)
	waitServiceState(t, service, svc.Running)

	if stopped, err := stopWindowsServiceIfRunning(context.Background(), manager, name); !stopped || err != nil {
		t.Fatalf("stop: stopped=%v err=%v", stopped, err)
	}
	if stopped, err := stopWindowsServiceIfRunning(context.Background(), manager, name); stopped || err != nil {
		t.Fatalf("stop of a stopped service: stopped=%v err=%v", stopped, err)
	}
	restartWindowsService(manager, name)
	waitServiceState(t, service, svc.Running)
}

// slowStopHandler reports a pending stop for three seconds before it ends.
type slowStopHandler struct{}

func (slowStopHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop}
	for request := range requests {
		switch request.Cmd {
		case svc.Interrogate:
			status <- request.CurrentStatus
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending, WaitHint: 10_000}
			time.Sleep(3 * time.Second)
			return false, 0
		}
	}
	return false, 0
}

func TestHelperStopsSlowlyAsTheTestService(t *testing.T) {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		t.Skip("runs only as the service of TestRestartOwnedServiceWaitsOutAPendingStop")
	}
	_ = svc.Run("", slowStopHandler{})
}

// win-diff-1 W7 (review): paperboatd's restart of PaperboatSshd after an update started it while a stop was still
// pending (the start fails, SSH stays down) once the caller's deadline ran out. The pending stop is waited out under
// its own bound and the service runs again; a stopped one is started too (a failed update may have stopped it).
func TestRestartOwnedServiceWaitsOutAPendingStop(t *testing.T) {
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
	name := fmt.Sprintf("PaperboatSlowStop%d", os.Getpid())
	service, err := manager.CreateService(name, executable, mgr.Config{StartType: mgr.StartManual, DisplayName: name}, "-test.run=^TestHelperStopsSlowlyAsTheTestService$")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = service.Control(svc.Stop)
		_ = service.Delete()
		_ = service.Close()
	})
	if err := restartOwnedService(t.Context(), manager, name, executable); err != nil {
		t.Fatalf("a stopped service: %v", err)
	}
	waitServiceState(t, service, svc.Running)
	if _, err := service.Control(svc.Stop); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second) // spent while the stop is pending
	defer cancel()
	if err := restartOwnedService(ctx, manager, name, executable); err != nil {
		t.Fatalf("a pending stop: %v", err)
	}
	if status, err := service.Query(); err != nil || status.State != svc.Running {
		t.Fatalf("after the restart: %+v, %v", status, err)
	}
	if err := restartOwnedService(t.Context(), manager, name, `C:\Other\pb.exe`); err == nil {
		t.Fatal("a service running another program was restarted")
	}
}

// stuckStartHandler never leaves StartPending (it ends after 20 seconds so the test can delete the service).
type stuckStartHandler struct{}

func (stuckStartHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 30_000}
	time.Sleep(20 * time.Second)
	return false, 0
}

func TestHelperStaysStartPendingAsTheTestService(t *testing.T) {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		t.Skip("runs only as the service of TestWindowsServiceStartWaitErrorNamesTheStuckService")
	}
	_ = svc.Run("", stuckStartHandler{})
}

// A Windows test machine's upgrade hung with a service in StartPending and the install said only "context deadline
// exceeded": the error names the service, the state it is stuck in and how to look at it.
func TestWindowsServiceStartWaitErrorNamesTheStuckService(t *testing.T) {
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
	name := fmt.Sprintf("PaperboatStuckStart%d", os.Getpid())
	service, err := manager.CreateService(name, executable, mgr.Config{StartType: mgr.StartManual, DisplayName: name}, "-test.run=^TestHelperStaysStartPendingAsTheTestService$")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		waitServiceState(t, service, svc.Stopped)
		_ = service.Delete()
		_ = service.Close()
	})
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = waitWindowsServiceRunning(ctx, manager, name)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cause lost: %v", err)
	}
	for _, want := range []string{name, "start pending", "sc.exe queryex " + name} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q missing from %q", want, err)
		}
	}
}
