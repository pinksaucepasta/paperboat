//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWorkerListenerFileDuplicatesCloexecAndKeepsServing(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	tcpListener := listener.(*net.TCPListener)
	address := tcpListener.Addr().String()

	file, err := listenerFile(tcpListener)
	if err != nil {
		t.Fatalf("listenerFile: %v", err)
	}
	if file == nil {
		t.Fatal("listenerFile returned a nil file")
	}
	defer func() { _ = file.Close() }()

	fdFlags, err := unix.FcntlInt(file.Fd(), unix.F_GETFD, 0)
	if err != nil {
		t.Fatalf("F_GETFD on the duplicate: %v", err)
	}
	if fdFlags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("duplicate fd flags = %#x, want FD_CLOEXEC set", fdFlags)
	}
	statusFlags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatalf("F_GETFL on the duplicate: %v", err)
	}
	if statusFlags&unix.O_NONBLOCK == 0 {
		t.Fatalf("duplicate status flags = %#x, want O_NONBLOCK kept (the shared socket must not flip to blocking)", statusFlags)
	}

	raw, err := tcpListener.SyscallConn()
	if err != nil {
		t.Fatalf("SyscallConn on the original listener: %v", err)
	}
	var originalFD uintptr
	if err := raw.Control(func(fd uintptr) { originalFD = fd }); err != nil {
		t.Fatalf("Control on the original listener: %v", err)
	}
	if originalFD == 0 || file.Fd() == originalFD {
		t.Fatalf("duplicate fd = %d, original fd = %d, want a distinct duplicate", file.Fd(), originalFD)
	}

	dupListener, err := net.FileListener(file)
	if err != nil {
		t.Fatalf("FileListener on the duplicate: %v", err)
	}
	defer func() { _ = dupListener.Close() }()
	dupTCPListener, ok := dupListener.(*net.TCPListener)
	if !ok {
		t.Fatalf("FileListener type = %T, want *net.TCPListener", dupListener)
	}
	if dupTCPListener.Addr().String() != address {
		t.Fatalf("duplicate address = %s, want %s", dupTCPListener.Addr().String(), address)
	}

	if err := listener.Close(); err != nil {
		t.Fatalf("close the original listener: %v", err)
	}
	if err := dupTCPListener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("deadline on the duplicate listener: %v", err)
	}
	conn, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		t.Fatalf("dial after closing the original listener: %v", err)
	}
	defer func() { _ = conn.Close() }()
	accepted, err := dupTCPListener.Accept()
	if err != nil {
		t.Fatalf("accept on the duplicate after the original closed: %v", err)
	}
	_ = accepted.Close()
}

type workerErrConn struct{ err error }

func (c workerErrConn) SyscallConn() (syscall.RawConn, error) { return nil, c.err }

type workerControlErrConn struct{ err error }

func (c workerControlErrConn) SyscallConn() (syscall.RawConn, error) { return c, nil }
func (c workerControlErrConn) Control(func(uintptr)) error           { return c.err }
func (workerControlErrConn) Read(func(uintptr) bool) error           { return syscall.EINVAL }
func (workerControlErrConn) Write(func(uintptr) bool) error          { return syscall.EINVAL }

type workerBadFDConn struct{ fd uintptr }

func (c workerBadFDConn) SyscallConn() (syscall.RawConn, error) { return c, nil }
func (c workerBadFDConn) Control(f func(uintptr)) error {
	f(c.fd)
	return nil
}
func (workerBadFDConn) Read(func(uintptr) bool) error  { return syscall.EINVAL }
func (workerBadFDConn) Write(func(uintptr) bool) error { return syscall.EINVAL }

func TestWorkerListenerFilePropagatesErrors(t *testing.T) {
	syscallErr := errors.New("cov syscall conn failure")
	controlErr := errors.New("cov control failure")
	for _, tc := range []struct {
		name     string
		listener syscall.Conn
		want     error
	}{
		{"syscall conn error", workerErrConn{err: syscallErr}, syscallErr},
		{"control error", workerControlErrConn{err: controlErr}, controlErr},
		{"duplicate on a bad fd", workerBadFDConn{fd: uintptr(1 << 20)}, syscall.EBADF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := listenerFile(tc.listener)
			if file != nil {
				t.Fatalf("file = %v, want nil on error", file)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
