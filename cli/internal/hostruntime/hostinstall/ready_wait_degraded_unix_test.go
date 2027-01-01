//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// An online machine whose host child is not ready is reported with the reason and the repair command,
// not as a bare deadline.
func TestWaitDaemonReadyReportsTheDegradedDaemonHealth(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.readyWait = 300 * time.Millisecond
	h.ready = func(context.Context) error {
		// Degraded as `pb service` names it: online, host not ready.
		return readyFrom(adminapi.Status{Online: true})
	}
	err := h.waitReady(context.Background())
	if err == nil {
		t.Fatal("a degraded host counted as ready")
	}
	if !strings.Contains(err.Error(), "its host process is not ready yet") || !strings.Contains(err.Error(), "run `pb doctor`") {
		t.Fatalf("degraded readiness error names neither the cause nor the repair: %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("degraded readiness error is a bare deadline, not the daemon's state: %v", err)
	}
}
