//go:build !windows

package daemonrpc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

func testSocket(t *testing.T) string {
	t.Helper()
	dir := shorttemp.Dir(t)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "daemon.sock")
}

func TestListenerPreservesLiveSocketAndUnrelatedFile(t *testing.T) {
	path := testSocket(t)
	first, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := Listen(path); err == nil {
		second.Close()
		t.Fatal("second daemon acquired live socket")
	} else if !errors.Is(err, localapi.ErrAlreadyRunning) {
		t.Fatalf("live socket: err = %v, want ErrAlreadyRunning: an update waits for the previous host child on it", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if listener, err := Listen(path); err == nil {
		listener.Close()
		t.Fatal("removed unrelated file")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "preserve" {
		t.Fatal("existing file changed", err)
	}
}

func TestDaemonSocketTrustsOnlyThisUserAndRoot(t *testing.T) {
	if !trustedPeerUID(os.Geteuid()) || !trustedPeerUID(0) {
		t.Fatal("this user or root refused")
	}
	if os.Geteuid() != 12345 && trustedPeerUID(12345) {
		t.Fatal("another account trusted")
	}
}

// The peer check reads real kernel credentials: a same-user connection passes on both ends.
func TestDaemonSocketPeerCheckAcceptsThisUser(t *testing.T) {
	path := filepath.Join(shorttemp.Dir(t), "daemon.sock")
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan error, 1)
	checked := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			// Closing before the client reads its peer credentials makes macOS answer ENOTCONN.
			<-checked
			_ = conn.Close()
		}
		accepted <- err
	}()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = checkPeer(conn)
	close(checked)
	if err != nil {
		t.Fatalf("client-side peer check: %v", err)
	}
	if err := <-accepted; err != nil {
		t.Fatalf("server refused this user: %v", err)
	}
}

// A daemon socket that accepts but never answers (a wedged daemon) fails Dial within dialTimeout even when the
// caller's context has no deadline.
func TestDialIsBoundedWithoutACallerDeadline(t *testing.T) {
	original := dialTimeout
	dialTimeout = 200 * time.Millisecond
	t.Cleanup(func() { dialTimeout = original })
	path := filepath.Join(shorttemp.Dir(t), "daemon.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	began := time.Now()
	if conn, err := Dial(context.Background(), path); err == nil {
		_ = conn.Close()
		t.Fatal("Dial reached a server that never answers")
	}
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Fatalf("Dial took %v", elapsed)
	}
}
