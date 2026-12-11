//go:build linux || darwin

package daemoncmd

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// waitWorkSocketListening must not report ready before the work socket accepts: paperboatd would
// otherwise judge a host child whose local daemon never came up as ready.
func TestCovR2HostChildBWaitWorkSocketListeningWaitsForListener(t *testing.T) {
	address := filepath.Join(shorttemp.Dir(t), "work.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- waitWorkSocketListening(ctx, address) }()

	select {
	case err := <-done:
		t.Fatalf("returned %v before any listener existed", err)
	case <-time.After(100 * time.Millisecond):
	}

	listener, err := net.Listen("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("err = %v, want nil once the socket listens", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitWorkSocketListening did not return after the listener appeared")
	}
}

// A cancelled context ends the wait with ctx.Err() instead of polling forever.
func TestCovR2HostChildBWaitWorkSocketListeningReturnsContextCanceled(t *testing.T) {
	address := filepath.Join(shorttemp.Dir(t), "work.sock")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- waitWorkSocketListening(ctx, address) }()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitWorkSocketListening hung on a cancelled context with no listener")
	}
}
