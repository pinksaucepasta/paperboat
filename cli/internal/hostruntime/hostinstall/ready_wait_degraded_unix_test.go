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

// Restores the surviving half of main 15fc66e584
// TestWaitDaemonReadyReportsTheDegradedDaemonHealth
// (daemoncmd/service_readiness_unix_test.go:85) onto the tip's readiness owner, unixHost.waitReady
// (paperboatd_unix.go:501) with readyFrom (paperboatd_unix.go:257): an online machine whose host
// child is not ready is reported with the reason and the repair command, not as a bare deadline.
//
// Not restored: the typed *daemoncmd.DaemonDegraded carrying the health item's Title and Recovery.
// l9/p4 (07f8a171b6) deleted waitDaemonReady/degradedHealth/readinessFailure from
// daemoncmd/service_command.go, and the tip's adminapi.Status (adminapi/adminapi.go:163) carries no
// health items for a title to come from; DaemonDegraded (daemoncmd/service_command.go:47) has no
// producer left. Mutation that fails this test: waitReady returning its context error instead of
// wrapping the last failure.
func TestWaitDaemonReadyReportsTheDegradedDaemonHealth(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.readyWait = 300 * time.Millisecond
	h.ready = func(context.Context) error {
		// Degraded as StatusState names it (daemoncmd/service_command.go:114): online, host not ready.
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
