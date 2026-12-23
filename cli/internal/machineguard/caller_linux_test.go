package machineguard

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func acceptedPair(t *testing.T) (client, accepted net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if client, err = net.Dial("tcp4", listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if accepted, err = listener.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); accepted.Close() })
	return client, accepted
}

// The guard without rules lets in a program of its own user in its own container, and nobody else: another uid, the same
// uid in another container of the pod, or a caller the kernel cannot name.
func TestCheckCaller(t *testing.T) {
	uid := uint32(os.Geteuid())
	own := func(found uint32) (string, bool) { return "daemon", found == uid }
	client, accepted := acceptedPair(t)
	if _, daemon, err := checkCaller(accepted, lookupOwnersINETDiag, socketHeldHere, own); err != nil || daemon != "daemon" {
		t.Fatalf("this process's own connection: %q %v", daemon, err)
	}
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := checkCaller(accepted, lookupOwnersINETDiag, socketHeldHere, own); err != nil {
		t.Fatalf("a half-closed client: %v", err)
	}
	if _, _, err := checkCaller(accepted, lookupOwnersINETDiag, func(uint32) bool { return false }, own); !errors.Is(err, errAttributionElsewhere) {
		t.Fatalf("the same uid outside this container: %v", err)
	}
	as := func(owner socketOwner) lookupOwners {
		return func(tuple socketTuple) ([]socketOwner, error) { owner.Tuple = tuple; return []socketOwner{owner}, nil }
	}
	held := func(uint32) bool { return true }
	if found, _, err := checkCaller(accepted, as(socketOwner{UID: uid + 1, Inode: 7, Established: true, Live: true}), held, own); found != uid+1 || !errors.Is(err, errAttributionNoDaemon) {
		t.Fatalf("another uid: %d %v", found, err)
	}
	if _, _, err := checkCaller(accepted, as(socketOwner{UID: uid, Established: true, Live: true}), held, own); err != error(errAttributionNotFound) {
		t.Fatalf("a client that hung up: %v", err)
	}
	if _, _, err := checkCaller(accepted, func(socketTuple) ([]socketOwner, error) { return nil, errors.New("no netlink") }, held, own); !errors.Is(err, errAttributionNotFound) {
		t.Fatalf("a caller the kernel cannot name: %v", err)
	}
}

// inUserMode makes this process a guard without root. As root (tools/cli-root-tests.sh) user mode is always off.
func inUserMode(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("user mode is off for root")
	}
	t.Setenv("PAPERBOAT_USER_MODE", "1")
}

// Through the whole path of a machine listener: the daemon gets the admitted connection, bytes and all, and release
// closes the port.
func TestCheckedListenerHandsOverAndReleases(t *testing.T) {
	inUserMode(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	checked, err := checkedListener(listener, strconv.Itoa(os.Geteuid()), 5432)
	if err != nil {
		t.Fatal(err)
	}
	file, err := checked.(*gatewayRoute).File()
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := newHandoffListener(file, netip.MustParseAddr("127.0.0.1"), 5432)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Close()
	client, err := net.Dial("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	conn, err := daemon.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 2)
	if n, err := conn.Read(got); err != nil || string(got[:n]) != "hi" {
		t.Fatalf("%q %v", got[:n], err)
	}
	if err := shutdownListener(checked); err != nil {
		t.Fatal(err)
	}
	if late, err := net.DialTimeout("tcp4", address, time.Second); err == nil {
		late.Close()
		t.Fatal("the port still answers after release")
	}
}

func TestRefusedCallerIsNamedForAPerson(t *testing.T) {
	_, accepted := acceptedPair(t)
	refuseCaller(accepted.LocalAddr(), 34, errAttributionNotFound)
	if text := lastRefusedCaller(); strings.Contains(text, "34") {
		t.Fatalf("a client that hung up is reported as refused: %q", text)
	}
	refuseCaller(accepted.LocalAddr(), 33, errAttributionNoDaemon)
	if text := lastRefusedCaller(); !strings.Contains(text, "user id 33") || !strings.Contains(text, accepted.LocalAddr().String()) {
		t.Fatalf("%q", text)
	}
}

// The daemon learns that the kernel keeps low ports for root through the guard's socket, not only inside the guard.
func TestLowPortsRefusedCrossesTheSocket(t *testing.T) {
	inUserMode(t)
	err := fmt.Errorf("create protected listener: %w", classifyProtectedBindError(syscall.EACCES))
	if got := responseError(response{Error: err.Error(), ErrorCode: errorCode(err)}); !IsLowPortsRefused(got) || !errors.Is(got, ErrListenerRefused) {
		t.Fatalf("%v", got)
	}
}

// Only its own user reaches the control socket of a guard without root.
func TestUserModeControlSocketIsPrivate(t *testing.T) {
	inUserMode(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { // whatever the umask
		t.Fatal(err)
	}
	path := filepath.Join(root, "guard", "control.sock")
	listener, err := listenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for name, want := range map[string]os.FileMode{filepath.Dir(path): 0o700, path: 0o600} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v %v, want %v", name, info.Mode(), err, want)
		}
	}
}

// The placeholder written for early children never replaces the list that holds the local CA.
func TestCABundlePlaceholderNeverReplacesTheList(t *testing.T) {
	t.Setenv("PAPERBOAT_USER_MODE", "1")
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil { // whatever the umask
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", state)
	system := filepath.Join(t.TempDir(), "system.crt")
	if err := os.WriteFile(system, []byte("system"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := systemTrustBundles
	systemTrustBundles = []string{system}
	t.Cleanup(func() { systemTrustBundles = previous })
	if err := errors.Join(writeCABundle(nil), writeCABundle([]byte("local")), writeCABundle(nil)); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(caBundlePath()); err != nil || string(data) != "system\nlocal" {
		t.Fatalf("%q %v", data, err)
	}
}
