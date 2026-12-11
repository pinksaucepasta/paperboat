//go:build linux

package machineguard

import (
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// covGuardNetNotifyServer stands in for systemd's NOTIFY_SOCKET for NotifyReady.
func covGuardNetNotifyServer(t *testing.T) (net.PacketConn, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notify.sock")
	server, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return server, path
}

func TestCovGuardNetNotifyReadySendsReadyToSystemd(t *testing.T) {
	t.Run("sends READY=1", func(t *testing.T) {
		server, path := covGuardNetNotifyServer(t)
		if err := server.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		t.Setenv("NOTIFY_SOCKET", path)
		if err := NotifyReady(); err != nil {
			t.Fatalf("NotifyReady: %v", err)
		}
		buf := make([]byte, 64)
		n, _, err := server.ReadFrom(buf)
		if err != nil {
			t.Fatalf("reading the notify datagram: %v", err)
		}
		if got := string(buf[:n]); got != "READY=1" {
			t.Fatalf("datagram = %q, want %q", got, "READY=1")
		}
	})

	t.Run("empty NOTIFY_SOCKET is a no-op and sends nothing", func(t *testing.T) {
		server, _ := covGuardNetNotifyServer(t)
		t.Setenv("NOTIFY_SOCKET", "")
		if err := NotifyReady(); err != nil {
			t.Fatalf("NotifyReady with no NOTIFY_SOCKET: %v", err)
		}
		if err := server.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		n, _, err := server.ReadFrom(buf)
		var netErr net.Error
		if err == nil {
			t.Fatalf("sent %q with an empty NOTIFY_SOCKET, want nothing", buf[:n])
		}
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("reading after no-op NotifyReady: %v, want a timeout", err)
		}
	})

	t.Run("missing socket path errors", func(t *testing.T) {
		t.Setenv("NOTIFY_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
		if err := NotifyReady(); err == nil {
			t.Fatal("NotifyReady to a missing socket returned nil; Serve would report a guard that systemd never saw ready")
		}
	})
}
