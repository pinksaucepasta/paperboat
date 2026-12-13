//go:build darwin || linux

package hostdproto

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A failed Listen (here: the socket cannot be chowned to a group this user is
// not a member of) must close the just-bound listener. closeUnixListener is
// what keeps the failure from leaking a bound socket that a retry would meet
// as ErrSocketActive, and SetUnlinkOnClose removes the path.
func TestCovR2HostdListenClosesListenerWhenOwnershipCannotBeSet(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can set ownership to any group; this failure needs a non-root user")
	}
	config := testSocketConfig(t)
	config.GID = covR2HostdNonMemberGID(t)
	server, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := server.Listen(config.SocketPath)
	if listener != nil {
		_ = listener.Close()
		t.Fatalf("Listen returned a listener %v alongside error %v", listener, err)
	}
	if err == nil || !strings.Contains(err.Error(), "ownership could not be set") {
		t.Fatalf("Listen error=%v, want the ownership failure", err)
	}
	if errors.Is(err, ErrSocketActive) {
		t.Fatalf("Listen error=%v must not report the socket active", err)
	}
	if _, statErr := os.Lstat(config.SocketPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("socket path after failed Listen: stat err=%v, want not-exist (listener leaked)", statErr)
	}
	// The same server, once ownership can be set, binds the same path: proof
	// the failed Listen left nothing bound or accepting behind.
	server.config.GID = os.Getegid()
	replacement, err := server.Listen(config.SocketPath)
	if err != nil {
		t.Fatalf("Listen after the ownership failure: %v", err)
	}
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
}

// closeUnixListener closes an open listener (unlinking its socket when
// SetUnlinkOnClose was set at bind) and swallows net.ErrClosed for one that
// is already closed, so a cleanup path can call it unconditionally.
func TestCovR2HostdCloseUnixListenerClosesOnceAndSwallowsAlreadyClosed(t *testing.T) {
	config := testSocketConfig(t)
	directory := filepath.Dir(config.SocketPath)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "covr2hostd.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	if err := closeUnixListener(listener); err != nil {
		t.Fatalf("closeUnixListener(open listener)=%v, want nil", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket file after closeUnixListener: stat err=%v, want not-exist", err)
	}
	if err := closeUnixListener(listener); err != nil {
		t.Fatalf("closeUnixListener(already closed)=%v, want nil (net.ErrClosed swallowed)", err)
	}
}

func covR2HostdNonMemberGID(t *testing.T) int {
	t.Helper()
	member := map[int]bool{os.Getegid(): true}
	if groups, err := os.Getgroups(); err == nil {
		for _, gid := range groups {
			member[gid] = true
		}
	}
	for gid := os.Getegid() + 1; ; gid++ {
		if !member[gid] {
			return gid
		}
	}
}
