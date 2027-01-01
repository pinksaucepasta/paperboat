//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// darwinSSHAnchor is the anchor below the guard's own with the managed SSH nat rules, so a connection reloads only them.
const darwinSSHAnchor = "/ssh"

// heldSocket is a bound, unconnected TCP socket the guard sends to a client and keeps a copy of.
type heldSocket struct {
	fd   int
	addr *net.TCPAddr
}

func (*heldSocket) Accept() (net.Conn, error) { return nil, errors.ErrUnsupported }
func (s *heldSocket) Addr() net.Addr          { return s.addr }
func (s *heldSocket) Close() error            { return unix.Close(s.fd) }
func (s *heldSocket) File() (*os.File, error) {
	fd, err := unix.FcntlInt(uintptr(s.fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "managed-ssh-source"), nil
}

// bindSSHSource takes a free port of 127.0.0.1; tests replace it and applySSHSources.
var bindSSHSource = func() (net.Listener, int, error) {
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, 0, err
	}
	var bound unix.Sockaddr
	if err = unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		err = darwinBindError(err, 0)
	} else {
		bound, err = unix.Getsockname(fd)
	}
	address, ok := bound.(*unix.SockaddrInet4)
	if err == nil && !ok {
		err = errors.New("managed SSH source socket has no IPv4 port")
	}
	if err != nil {
		return nil, 0, errors.Join(err, unix.Close(fd))
	}
	return &heldSocket{fd: fd, addr: &net.TCPAddr{IP: address.Addr[:], Port: address.Port}}, address.Port, nil
}

// applySSHSources makes rules the managed SSH nat rules. The policy check stays valid when nothing but them changed in PF.
var applySSHSources = func(ctx context.Context, rules string) error {
	darwinPlatform.Lock()
	defer darwinPlatform.Unlock()
	before, beforeErr := pfGeneration()
	loaded, err := darwinLoadSSHRulesLocked(ctx, rules)
	if err != nil {
		return err
	}
	if beforeErr == nil && before == darwinPlatform.verified && loaded != "" && darwinWithoutSSHAnchor(loaded) == darwinWithoutSSHAnchor(before) {
		darwinPlatform.verified = loaded
	}
	return nil
}

// darwinLoadSSHRulesLocked returns the pfGeneration it loaded the rules into ("" when unknown). That is read before the rules
// are read back, so another program's flush is seen either by the count below or by the next policy check.
func darwinLoadSSHRulesLocked(ctx context.Context, rules string) (string, error) {
	if _, err := darwinRun(ctx, rules, "/sbin/pfctl", "-a", darwinAnchor+darwinSSHAnchor, "-f", "-"); err != nil {
		return "", err
	}
	darwinPlatform.sshApplied = ""
	loaded, err := pfGeneration()
	if err != nil {
		loaded = ""
	}
	if rules == "" {
		return loaded, nil
	}
	applied, err := darwinSSHRules(ctx)
	if err != nil {
		return "", err
	}
	if strings.Count(applied, "\n") < strings.Count(rules, "\n") {
		return "", errors.New("another program removed the managed SSH rules while they were loaded")
	}
	darwinPlatform.sshApplied = applied
	return loaded, nil
}

func darwinSSHRules(ctx context.Context) (string, error) {
	rules, err := darwinRun(ctx, "", "/sbin/pfctl", "-a", darwinAnchor+darwinSSHAnchor, "-s", "nat")
	return pfNoise.ReplaceAllString(string(rules), ""), err
}

// darwinWithoutSSHAnchor is a pfGeneration without the line of the managed SSH anchor.
func darwinWithoutSSHAnchor(generation string) string {
	var rest strings.Builder
	for line := range strings.Lines(generation) {
		if !strings.HasPrefix(line, `"`+darwinAnchor+darwinSSHAnchor+`" `) {
			rest.WriteString(line)
		}
	}
	return rest.String()
}

// SSHSources makes the managed SSH bridge's connections through the guard, over one connection to it.
type SSHSources struct {
	mu     sync.Mutex
	client *Client
}

// Available reports whether a guard is there at all, busy or not: without one the bridge connects from 127.0.0.1, and with
// one that cannot give a source it must refuse the session instead.
func (s *SSHSources) Available(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, err := Connect(ctx, "")
	if err != nil {
		return false
	}
	_ = client.Close()
	return true
}

// Socket prepares one connection to 127.0.0.1:port that arrives from source; connect makes it.
func (s *SSHSources) Socket(ctx context.Context, source netip.Addr, port uint16) (connect func(context.Context) (net.Conn, error), err error) {
	for range 2 { // a guard that restarted ended the connection: once more over a new one
		var client *Client
		if client, err = s.connected(ctx); err != nil {
			return nil, err
		}
		if connect, err = client.sshSource(ctx, source, port); err == nil {
			return connect, nil
		}
		if !client.ended() {
			return nil, err // the guard's own answer
		}
		s.mu.Lock()
		if s.client == client {
			s.client = nil
		}
		s.mu.Unlock()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, err
		}
	}
	return nil, err
}

// Close ends the connection to the guard, and with it every source.
func (s *SSHSources) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		return nil
	}
	client := s.client
	s.client = nil
	return client.Close()
}

// ended reports a connection that is gone; a guard that answers with an error keeps it.
func (c *Client) ended() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn == nil
}

func (s *SSHSources) connected(ctx context.Context) (*Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		client, err := Connect(ctx, "")
		if err != nil {
			return nil, err
		}
		s.client = client
	}
	return s.client, nil
}

func (c *Client) sshSource(ctx context.Context, source netip.Addr, port uint16) (func(context.Context) (net.Conn, error), error) {
	_, file, err := c.exchange(ctx, request{Operation: "ssh_source", IP: source.String(), Port: int(port)})
	if err != nil {
		return nil, err
	}
	if file == nil {
		return nil, errors.New("machine guard returned no managed SSH socket")
	}
	defer file.Close()
	socket, local, err := pollableSocket(file)
	if err != nil {
		return nil, err // the port stays held until this guard connection ends
	}
	return func(ctx context.Context) (net.Conn, error) {
		defer socket.Close()
		conn, err := connectLoopback(ctx, socket, port)
		if err != nil {
			_ = socket.Close()
			c.releaseSSHSource(local)
			return nil, err
		}
		return &sshSourceConn{TCPConn: conn, release: func() { c.releaseSSHSource(local) }}, nil
	}, nil
}

// releaseSSHSource gives the port back. A failed request means this connection to the guard ended, which does the same.
func (c *Client) releaseSSHSource(port int) {
	go func() {
		defer safego.Report()
		_, _, _ = c.exchange(context.Background(), request{Operation: "ssh_source_release", Port: port})
	}()
}

// pollableSocket is a non-blocking copy of file's socket, and the socket's port.
func pollableSocket(file *os.File) (*os.File, int, error) {
	original, err := socketDescriptor(file)
	if err != nil {
		return nil, 0, err
	}
	fd, err := unix.FcntlInt(uintptr(original), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	bound, err := unix.Getsockname(fd)
	address, ok := bound.(*unix.SockaddrInet4)
	if err == nil && !ok {
		err = errors.New("machine guard returned no IPv4 socket")
	}
	if err = errors.Join(err, unix.SetNonblock(fd, true)); err != nil {
		return nil, 0, errors.Join(err, unix.Close(fd))
	}
	return os.NewFile(uintptr(fd), "managed-ssh-source"), address.Port, nil
}

// connectLoopback connects socket to 127.0.0.1:port; net.Dialer cannot take a socket that exists.
func connectLoopback(ctx context.Context, socket *os.File, port uint16) (*net.TCPConn, error) {
	if deadline, ok := ctx.Deadline(); ok {
		if err := socket.SetWriteDeadline(deadline); err != nil {
			return nil, err
		}
	}
	defer context.AfterFunc(ctx, func() { _ = socket.SetWriteDeadline(time.Now()) })()
	raw, err := socket.SyscallConn()
	if err != nil {
		return nil, err
	}
	started := false
	var connectErr error
	err = raw.Write(func(descriptor uintptr) bool {
		fd := int(descriptor)
		if !started {
			started = true
			connectErr = unix.Connect(fd, &unix.SockaddrInet4{Port: int(port), Addr: [4]byte{127, 0, 0, 1}})
			return !errors.Is(connectErr, unix.EINPROGRESS) && !errors.Is(connectErr, unix.EINTR)
		}
		status, optionErr := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
		if optionErr == nil && status != 0 {
			optionErr = unix.Errno(status)
		}
		if connectErr = optionErr; connectErr != nil {
			return true
		}
		_, connectErr = unix.Getpeername(fd)
		return !errors.Is(connectErr, unix.ENOTCONN) // still connecting
	})
	if err = errors.Join(ctx.Err(), connectErr, err); err != nil {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}, Err: err}
	}
	conn, err := net.FileConn(socket)
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

// sshSourceConn ends the connection itself on Close: the guard's copy of the socket would keep it open.
type sshSourceConn struct {
	*net.TCPConn
	once    sync.Once
	release func()
}

func (c *sshSourceConn) Close() error {
	c.once.Do(func() {
		if raw, err := c.SyscallConn(); err == nil {
			_ = raw.Control(func(fd uintptr) { _ = unix.Shutdown(int(fd), unix.SHUT_RDWR) }) // ENOTCONN: the peer reset it
		}
		c.release()
	})
	return c.TCPConn.Close()
}
