//go:build windows

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// L4: a host that is switched off (`pb service stop`, signed out) is serving once paperboatd answers; an online
// host must have its host child ready. The Unix rule (readyFrom).
func TestWindowsHostServing(t *testing.T) {
	for _, test := range []struct {
		name   string
		status adminapi.Status
		want   bool
	}{
		{"online and ready", adminapi.Status{Online: true, HostReady: true}, true},
		{"online, host child not ready", adminapi.Status{Online: true}, false},
		{"offline (stopped or signed out)", adminapi.Status{}, true},
		{"offline but ready", adminapi.Status{HostReady: true}, true},
	} {
		if got := windowsHostServing(test.status); got != test.want {
			t.Errorf("%s: serving = %v; want %v", test.name, got, test.want)
		}
	}
}

func TestWaitWindowsHostReadyAcceptsAnOfflineMachineAndTimesOutOnAnOnlineOneThatIsNotReady(t *testing.T) {
	original := adminStatusCall
	t.Cleanup(func() { adminStatusCall = original })
	answer := func(status adminapi.Status) {
		adminStatusCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
			result, _ := json.Marshal(status)
			return adminapi.Response{OK: true, Result: result}, nil
		}
	}
	answer(adminapi.Status{})
	if err := waitWindowsHostReady(context.Background(), time.Second); err != nil {
		t.Fatalf("an offline machine: %v", err)
	}
	answer(adminapi.Status{Online: true})
	if err := waitWindowsHostReady(context.Background(), 1500*time.Millisecond); err == nil || !strings.Contains(err.Error(), "not connected yet") {
		t.Fatalf("an online machine whose host child is not ready: %v", err)
	}
}

// Restored from main 15fc66e584 TestWaitWindowsLocalDaemonReadyNamesAMissingDaemon, adapted to the one-service
// model: the wait for the host to be ready ends with the step it waited for and the last thing it saw (here: the
// service is not running), not a bare deadline (paperboat_service_windows.go waitWindowsHostReady).
func TestWaitWindowsHostReadyNamesAMissingService(t *testing.T) {
	probe, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, err := adminapi.Call(probe, adminapi.Request{Op: adminapi.OpStatus})
	cancel()
	if !errors.Is(err, adminapi.ErrUnavailable) {
		t.Skipf("a Paperboat service answers on this computer: %v", err)
	}
	started := time.Now()
	err = waitWindowsHostReady(context.Background(), 1500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "waiting for Paperboat to start: ") || !strings.Contains(err.Error(), adminapi.ErrUnavailable.Error()) {
		t.Fatalf("the wait error does not name the missing service: %v", err)
	}
	if time.Since(started) > 10*time.Second {
		t.Fatalf("the wait ran %v past its 1.5 s bound", time.Since(started))
	}
}
