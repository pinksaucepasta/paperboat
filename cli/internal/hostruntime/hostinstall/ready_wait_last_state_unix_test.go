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

// Restores main 15fc66e584 TestWaitDaemonReadyReportsLastStateOnCancellation
// (daemoncmd/service_readiness_unix_test.go:69) onto the tip's readiness owner, unixHost.waitReady
// (paperboatd_unix.go:501). The old waitDaemonReady and its localapi snapshot are gone (l9/p4
// 07f8a171b6 rewired `pb service` through the admin socket); the tip has no DaemonState string to
// name, so the last observed failure is hostReady's error, retained by waitReady's %w wrap
// (paperboatd_unix.go:514), and the retry guidance is pb doctor. Not restored: the literal
// `last state was "degraded"` and "run pb status and retry" texts (no snapshot state on the tip).
//
// The first poll fails to reach the service at all; later polls reach paperboatd and report the
// host child not ready. The timeout error must name that last failure, not the first.
func TestWaitDaemonReadyReportsLastStateOnCancellation(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.readyWait = 600 * time.Millisecond
	calls := 0
	h.ready = func(context.Context) error {
		calls++
		if calls == 1 {
			return errors.New("dial unix admin socket: connection refused")
		}
		return readyFrom(adminapi.Status{Online: true, HostRunning: true})
	}
	err := h.waitReady(context.Background())
	if err == nil {
		t.Fatal("readiness succeeded against a host child that never became ready")
	}
	if !strings.Contains(err.Error(), "its host process is not ready yet") {
		t.Fatalf("readiness error does not name the last observed failure: %v", err)
	}
	if strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("readiness error kept an earlier failure instead of the last: %v", err)
	}
	if !strings.Contains(err.Error(), "run `pb doctor`") {
		t.Fatalf("readiness error does not name the retry: %v", err)
	}
	if calls < 2 {
		t.Fatalf("readiness polls = %d, want the last-state poll to have happened", calls)
	}
}

// The install's readiness error carries why paperboatd's host child did not start (macOS 2026-12-11: the
// fork/exec error was only in paperboatd.log, which the rollback then deleted).
func TestWaitReadyNamesTheHostChildStartFailure(t *testing.T) {
	h, _ := testHost(t, "darwin")
	h.readyWait = 300 * time.Millisecond
	h.ready = func(context.Context) error {
		return readyFrom(adminapi.Status{Online: true, HostFailure: "starting the host child failed: fork/exec /x/pb: invalid argument"})
	}
	err := h.waitReady(context.Background())
	if err == nil || !strings.Contains(err.Error(), "starting the host child failed: fork/exec /x/pb: invalid argument") {
		t.Fatalf("readiness error = %v, want the host child's start failure", err)
	}
}
