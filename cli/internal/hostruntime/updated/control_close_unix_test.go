//go:build darwin || linux

package updated

import (
	"net"
	"path/filepath"
	"testing"
)

// GO-32: serve closes the listener on cancellation, then run's deferred cleanup closes it again; that second close
// failed every clean updater stop with "use of closed network connection".
func TestCloseControlListenerAcceptsAlreadyClosedListener(t *testing.T) {
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "c.sock"))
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
