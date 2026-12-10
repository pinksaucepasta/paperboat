//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Restores the retention and recovery halves of main 15fc66e584
// TestWaitDaemonReadyRetainsSocketFailureAndRecovers
// (daemoncmd/service_readiness_unix_test.go:101) onto the tip's readiness owner, unixHost.waitReady
// (paperboatd_unix.go:501): the socket failure that ended the wait is retained typed (errors.As
// finds the *net.OpError through waitReady's %w wrap, paperboatd_unix.go:514), and a fresh wait
// succeeds once the service answers.
//
// Not restored: errors.Is(err, context.DeadlineExceeded) and hiding the socket path from the error
// text. l9/p4 (07f8a171b6) deleted readinessFailure, whose fixed Error() string joined the deadline
// without naming the login user's socket path; the tip's waitReady wraps the last error as-is, and
// its socket is the fixed statedir.AdminSocket() path (adminapi/client_unix.go:24), named to the
// administrator running install/doctor as every Unix socket error names its address. Mutation that
// fails this test: dropping %w (the last error) from waitReady's timeout error.
func TestWaitDaemonReadyRetainsSocketFailureAndRecovers(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.readyWait = 300 * time.Millisecond
	h.ready = func(context.Context) error {
		return &net.OpError{Op: "dial", Net: "unix", Addr: &net.UnixAddr{Net: "unix", Name: "admin.sock"}, Err: syscall.ECONNREFUSED}
	}
	err := h.waitReady(context.Background())
	var socketFailure *net.OpError
	if !errors.As(err, &socketFailure) {
		t.Fatalf("readiness discarded the socket failure: %v", err)
	}
	if !strings.Contains(err.Error(), "run `pb doctor`") {
		t.Fatalf("readiness error does not name the retry: %v", err)
	}
	// The service comes up: a fresh wait recovers (the old test's second, healthy waitDaemonReady).
	h.ready = func(context.Context) error { return nil }
	if err := h.waitReady(context.Background()); err != nil {
		t.Fatalf("fresh ready service did not recover: %v", err)
	}
}
