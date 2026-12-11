//go:build linux || darwin

package machineguard

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// lockState needs no privilege itself (only its production callers' root-owned
// directories do), so exclusion, release and the symlink refusal run unprivileged.
func TestCovGuardSrvLockStateExcludesReleasesAndRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")

	first, err := lockState(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode: info=%v err=%v, want 0600", info, err)
	}
	second, err := lockState(path)
	if !errors.Is(err, errGuardRunning) {
		t.Fatalf("second lock err = %v, want errGuardRunning", err)
	}
	if second != nil {
		second.Close()
		t.Fatal("second lock returned a closer while the first holds the lock")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := lockState(path)
	if err != nil || third == nil {
		t.Fatalf("reacquire after close: closer=%v err=%v, want a fresh lock", third, err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dir, "target")
	sentinel := []byte("covguardsrv lock target\n")
	if err := os.WriteFile(target, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked.lock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	closer, err := lockState(link)
	if err == nil {
		closer.Close()
		t.Fatal("lockState followed the symlink at the lock path")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("symlink lock err = %v, want ELOOP from O_NOFOLLOW", err)
	}
	if closer != nil {
		closer.Close()
		t.Fatal("symlink lock returned a closer")
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, sentinel) {
		t.Fatalf("symlink target changed: %q err=%v, want byte-identical %q", got, err, sentinel)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("lock path is no longer the planted symlink: info=%v err=%v", info, err)
	}
}

// requirePrivilege reads the real euid, so each runner asserts its own side:
// root passes, non-root is refused with the exact message.
func TestCovGuardSrvRequirePrivilege(t *testing.T) {
	err := requirePrivilege()
	if os.Geteuid() == 0 {
		if err != nil {
			t.Fatalf("root requirePrivilege = %v, want nil", err)
		}
		return
	}
	if err == nil || err.Error() != "machine guard must run as root" {
		t.Fatalf("non-root requirePrivilege = %v, want refusal as root", err)
	}
}

func covGuardSrvSocketPath(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("listenControl requires root-owned directories")
	}
	return filepath.Join(shorttemp.Dir(t), "c.sock")
}

func covGuardSrvDialAndAccept(t *testing.T, listener controlListener, path string) {
	t.Helper()
	live, ok := listener.(unixControlListener)
	if !ok {
		t.Fatalf("listener type %T, want unixControlListener", listener)
	}
	if err := live.UnixListener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept dialed client: %v", err)
	}
	accepted.Close()
}

// A regular file at the control path is refused and its bytes preserved: the
// socket check must fire before any removal.
func TestCovGuardSrvListenControlPreservesRegularFile(t *testing.T) {
	path := covGuardSrvSocketPath(t)
	sentinel := []byte("covguardsrv regular file\n")
	if err := os.WriteFile(path, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := listenControl(path)
	if err == nil || err.Error() != "refusing non-socket guard path" {
		t.Fatalf("listenControl on regular file: listener=%v err=%v, want the non-socket refusal", listener, err)
	}
	if listener != nil {
		listener.Close()
		t.Fatal("listenControl on regular file returned a listener")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, sentinel) {
		t.Fatalf("regular file changed: %q err=%v, want byte-identical %q", got, err, sentinel)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("path is no longer the planted regular file: info=%v err=%v", info, err)
	}
}

// A live socket is refused as already active, and the refusal leaves the live
// listener accepting: the path must not be removed from under it.
func TestCovGuardSrvListenControlRefusesLiveSocket(t *testing.T) {
	path := covGuardSrvSocketPath(t)
	first, err := listenControl(path)
	if err != nil || first == nil {
		t.Fatalf("first listenControl: listener=%v err=%v, want a live listener", first, err)
	}
	defer first.Close()

	second, err := listenControl(path)
	if err == nil || err.Error() != "machine guard socket already active" {
		t.Fatalf("second listenControl: listener=%v err=%v, want the already-active refusal", second, err)
	}
	if second != nil {
		second.Close()
		t.Fatal("second listenControl returned a listener over the live socket")
	}
	covGuardSrvDialAndAccept(t, first, path)
}

// A stale socket (file left, nobody listening) is replaced: listenControl
// removes it, binds a new socket our client can reach, chmodded 0666.
func TestCovGuardSrvListenControlReplacesStaleSocket(t *testing.T) {
	path := covGuardSrvSocketPath(t)
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale fixture is not a socket file: info=%v err=%v", info, err)
	}
	if conn, err := net.DialTimeout("unix", path, 100*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("stale fixture still accepts dials; it is not stale")
	}

	listener, err := listenControl(path)
	if err != nil || listener == nil {
		t.Fatalf("listenControl over stale socket: listener=%v err=%v, want a replacement listener", listener, err)
	}
	defer listener.Close()
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o666 {
		t.Fatalf("replacement socket: info=%v err=%v, want a 0666 socket", info, err)
	}
	covGuardSrvDialAndAccept(t, listener, path)
}
