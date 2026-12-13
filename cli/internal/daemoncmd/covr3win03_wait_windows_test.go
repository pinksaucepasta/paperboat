//go:build windows

package daemoncmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

func covR3win03WaitPipeName(t *testing.T) string {
	t.Helper()
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`\\.\pipe\paperboat-covr3win03-wait-%s`, hex.EncodeToString(random))
}

// waitWorkSocketListening must not report ready before the work pipe accepts: paperboatd would
// otherwise judge a host child whose local daemon never came up as ready.
func TestCovR3Win03WaitWorkSocketListeningWaitsForListenerOnWindows(t *testing.T) {
	address := covR3win03WaitPipeName(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- waitWorkSocketListening(ctx, address) }()

	select {
	case err := <-done:
		t.Fatalf("returned %v before any listener existed", err)
	case <-time.After(100 * time.Millisecond):
	}

	listener, err := winio.ListenPipe(address, nil)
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
			t.Fatalf("err = %v, want nil once the pipe listens", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitWorkSocketListening did not return after the listener appeared")
	}
}

// A cancelled context ends the wait with ctx.Err() instead of polling forever.
func TestCovR3Win03WaitWorkSocketListeningReturnsContextCanceledOnWindows(t *testing.T) {
	address := covR3win03WaitPipeName(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- waitWorkSocketListening(ctx, address) }()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitWorkSocketListening hung on a cancelled context with no listener")
	}
}
