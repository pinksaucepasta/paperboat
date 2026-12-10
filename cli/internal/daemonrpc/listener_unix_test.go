//go:build !windows

package daemonrpc

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestExplicitCleanupRetiresClosedListenerLockWithoutRemovingForeignFiles(t *testing.T) {
	path := testSocket(t)
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Fatal("normal shutdown must retain lock", err)
	}
	foreign := filepath.Join(filepath.Dir(path), "foreign")
	if err := os.WriteFile(foreign, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupUnusedAddress(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("uninstall retained lock", err)
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "preserve" {
		t.Fatal("foreign file changed", err)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	if err := cleanupUnusedAddress(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("empty runtime namespace retained", err)
	}
}

func TestExplicitCleanupRejectsHeldAndMalformedLocks(t *testing.T) {
	for _, kind := range []string{"held", "mode", "symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			path := testSocket(t)
			lock := path + ".lock"
			if err := os.WriteFile(lock, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "held":
				f, err := os.OpenFile(lock, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
				defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			case "mode":
				if err := os.Chmod(lock, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(lock, lock+".foreign"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(lock+".foreign", lock); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(lock, lock+".foreign"); err != nil {
					t.Fatal(err)
				}
			}
			if err := cleanupUnusedAddress(context.Background(), path); err == nil {
				t.Fatal("unsafe lock accepted")
			}
			if _, err := os.Lstat(lock); err != nil {
				t.Fatal("unsafe lock removed", err)
			}
		})
	}
}

// macOS root's runtime directory is reached through the root-owned /var link: uninstall must accept a trusted
// link above the directory, and still refuse one that leads somewhere another account can change.
func TestExplicitCleanupFollowsATrustedAncestorLink(t *testing.T) {
	real := filepath.Dir(testSocket(t))
	parent := shorttemp.Dir(t)
	if err := os.Symlink(filepath.Dir(real), filepath.Join(parent, "link")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "link", filepath.Base(real), "daemon.sock")
	if err := os.WriteFile(path+".lock", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0777); err != nil {
		t.Fatal(err)
	}
	// P-10: below a directory another account can change nothing is removed, yet a stopped daemon is no failure.
	if err := cleanupUnusedAddress(context.Background(), path); err != nil {
		t.Fatalf("a stopped daemon below an untrusted ancestor failed the cleanup: %v", err)
	}
	if _, err := os.Lstat(path + ".lock"); err != nil {
		t.Fatal("a link another account can replace was followed:", err)
	}
	live, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanupUnusedAddress(context.Background(), path); err == nil {
		t.Fatal("a daemon still answering below an untrusted ancestor passed the cleanup")
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := cleanupUnusedAddress(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(real); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("runtime directory behind the link retained", err)
	}
}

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

// P-01/P-10: a killed daemon leaves its socket behind (only a clean Close unlinks it); the cleanup removes a socket
// nobody answers on, with or without the lock, and still refuses a live daemon's socket and a path that is no socket.
func TestExplicitCleanupRemovesAKilledDaemonsSocket(t *testing.T) {
	stale := func(t *testing.T, path string) {
		t.Helper()
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		listener.SetUnlinkOnClose(false)
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Fatal("stale socket not left behind", err)
		}
	}
	for _, withLock := range []bool{true, false} {
		path := testSocket(t)
		stale(t, path)
		if withLock {
			if err := os.WriteFile(path+".lock", nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := cleanupUnusedAddress(context.Background(), path); err != nil {
			t.Fatalf("lock=%v: stale socket refused: %v", withLock, err)
		}
		if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("lock=%v: runtime directory retained: %v", withLock, err)
		}
	}

	path := testSocket(t)
	live, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := cleanupUnusedAddress(context.Background(), path); err == nil {
		t.Fatal("a live daemon's socket was cleaned up")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatal("live socket removed", err)
	}

	path = testSocket(t)
	if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupUnusedAddress(context.Background(), path); err == nil {
		t.Fatal("a non-socket daemon path was accepted")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "preserve" {
		t.Fatal("non-socket path changed", err)
	}
}
