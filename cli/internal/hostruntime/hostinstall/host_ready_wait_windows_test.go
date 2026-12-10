//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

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
