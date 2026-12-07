package localapi

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// A daemon that accepts the snapshot request and never answers ends with ErrDaemonNotAnswering instead of hanging
// pb status for good (issue #141); a caller's own cancellation stays a cancellation.
func TestSnapshotFromADaemonThatNeverAnswersTimesOut(t *testing.T) {
	floor := snapshotTimeoutFloor
	snapshotTimeoutFloor = 200 * time.Millisecond
	t.Cleanup(func() { snapshotTimeoutFloor = floor })
	silent := func(context.Context) (net.Conn, error) {
		local, remote := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, remote) }() // reads the request, never answers
		t.Cleanup(func() { _ = remote.Close() })
		return local, nil
	}
	client := newClientWithDial("/nonexistent/paperboat.sock", 10*time.Millisecond, silent)
	started := time.Now()
	if _, err := client.Snapshot(t.Context()); !errors.Is(err, ErrDaemonNotAnswering) || time.Since(started) > 5*time.Second {
		t.Fatalf("silent daemon: err=%v after %v, want ErrDaemonNotAnswering after the floor", err, time.Since(started))
	}
	// A client timeout longer than the floor is the bound.
	started = time.Now()
	if _, err := newClientWithDial("/nonexistent/paperboat.sock", 600*time.Millisecond, silent).Snapshot(t.Context()); !errors.Is(err, ErrDaemonNotAnswering) || time.Since(started) < 500*time.Millisecond {
		t.Fatalf("longer client timeout: err=%v after %v, want ErrDaemonNotAnswering after about 600ms", err, time.Since(started))
	}
	// A caller's shorter deadline stays the caller's.
	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	if _, err := client.Snapshot(short); errors.Is(err, ErrDaemonNotAnswering) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("caller deadline: err=%v, want context.DeadlineExceeded and not ErrDaemonNotAnswering", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := client.Snapshot(ctx); errors.Is(err, ErrDaemonNotAnswering) || !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation: err=%v, want context.Canceled and not ErrDaemonNotAnswering", err)
	}
}
