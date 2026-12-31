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

// The socket failure that ended the wait is retained typed (errors.As finds the *net.OpError), and a
// fresh wait succeeds once the service answers.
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
