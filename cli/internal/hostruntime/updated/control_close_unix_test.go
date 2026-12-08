//go:build darwin || linux

package updated

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// GO-32: serve closes the listener on cancellation, then run's deferred cleanup closes it again; that second close
// failed every clean updater stop with "use of closed network connection".
func TestCloseControlListenerAcceptsAlreadyClosedListener(t *testing.T) {
	// t.TempDir is too long for a unix socket path on macOS (104 bytes).
	dir, err := os.MkdirTemp("/tmp", "pbcl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := closeControlListener(listener); err != nil {
		t.Fatalf("second close reported: %v", err)
	}
}
