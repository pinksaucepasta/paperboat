//go:build linux || darwin

package adminapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// The socket paperboatd opened reaches the worker working, and still non-blocking: a blocking one could not be cancelled.
func TestOpenLANHandsTheSocketOver(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.SetNonblock(pair[0], true); err != nil {
		t.Fatal(err)
	}
	far := os.NewFile(uintptr(pair[1]), "far")
	defer far.Close()
	sup := &fakeSupervisor{file: os.NewFile(uintptr(pair[0]), "near")}
	serveForTest(t, func(net.Conn) (Role, error) { return RoleUser, nil }, sup)
	args := LANOpenArgs{TCP: netip.MustParseAddrPort("192.168.1.20:22")}
	file, err := OpenLAN(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := file.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		if flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0); err != nil || flags&unix.O_NONBLOCK == 0 {
			t.Errorf("flags = %#x, %v: the socket blocks", flags, err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("hello"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	// The end of file shows that paperboatd kept no copy of the socket.
	if got, err := io.ReadAll(far); err != nil || string(got) != "hello" {
		t.Fatalf("read %q, %v", got, err)
	}
}

// What the system said about the host reaches the worker as that same error, and a refusal as its sentence.
func TestOpenLANReportsWhyThereIsNoSocket(t *testing.T) {
	sup := &fakeSupervisor{err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
	serveForTest(t, func(net.Conn) (Role, error) { return RoleUser, nil }, sup)
	args := LANOpenArgs{TCP: netip.MustParseAddrPort("192.168.1.20:22")}
	if file, err := OpenLAN(context.Background(), args); file != nil || !errors.Is(err, syscall.EHOSTUNREACH) {
		t.Fatalf("file=%v err=%v", file, err)
	}
	sup.err = errors.New("target refused on this machine")
	if file, err := OpenLAN(context.Background(), args); file != nil || err == nil || err.Error() != "target refused on this machine" {
		t.Fatalf("file=%v err=%v", file, err)
	}
}
