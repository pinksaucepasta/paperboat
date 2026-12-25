//go:build darwin || linux

package lanscan

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// OpenTCP starts a TCP connection to one host of this machine's own networks and returns the socket at once, still
// connecting: paperboatd (root) opens it for the host worker, which waits for it and carries the traffic (Connected).
// It repeats the checks the worker's dialer made: nothing Refused names, and nothing beyond the machine's own networks,
// which the worker reaches without root. Prior art: tailscale/tb lanlord hands LAN sockets over the same way.
func OpenTCP(target netip.AddrPort) (*os.File, error) {
	return openLocal(target, unix.SOCK_STREAM)
}

// OpenUDP is OpenTCP for UDP: the socket is connected to the host, so it hears nobody else.
func OpenUDP(target netip.AddrPort) (*os.File, error) { return openLocal(target, unix.SOCK_DGRAM) }

func openLocal(target netip.AddrPort, kind int) (*os.File, error) {
	own, err := InterfacePrefixes()
	if err != nil {
		return nil, err
	}
	if err := localTarget(target, own); err != nil {
		return nil, err
	}
	return openSocket(target, kind)
}

func localTarget(target netip.AddrPort, own []netip.Prefix) error {
	addr := target.Addr()
	if !target.IsValid() || target.Port() == 0 || addr.Zone() != "" || addr.Is4In6() {
		return fmt.Errorf("%w: %s is not a plain address and port", ErrRefusedTarget, target)
	}
	if reason := Refused(addr, own); reason != "" {
		return fmt.Errorf("%w: %s is %s", ErrRefusedTarget, addr, reason)
	}
	if !onOwnSubnet(addr, own) {
		return fmt.Errorf("%w: %s is not on this machine's own networks", ErrRefusedTarget, addr)
	}
	return nil
}

func openSocket(target netip.AddrPort, kind int) (*os.File, error) {
	family, address := unix.AF_INET6, unix.Sockaddr(&unix.SockaddrInet6{Port: int(target.Port()), Addr: target.Addr().As16()})
	if target.Addr().Is4() {
		family, address = unix.AF_INET, &unix.SockaddrInet4{Port: int(target.Port()), Addr: target.Addr().As4()}
	}
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(family, kind, 0)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	if err = unix.SetNonblock(fd, true); err == nil {
		err = unix.Connect(fd, address)
	}
	if err != nil && !errors.Is(err, unix.EINPROGRESS) {
		return nil, errors.Join(os.NewSyscallError("connect", err), unix.Close(fd))
	}
	return os.NewFile(uintptr(fd), "lan-target"), nil
}

// OpenWake opens the UDP socket a Wake-on-LAN packet for target is sent on: the broadcast address of this machine's
// network that holds target, port 9.
func OpenWake(target netip.Addr) (*os.File, error) {
	conn, err := dialWake(target)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return conn.File()
}

// Connected waits until the socket OpenTCP returned is connected, or gives the reason it is not. It takes file over.
func Connected(ctx context.Context, file *os.File) (net.Conn, error) {
	defer file.Close()
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = file.SetWriteDeadline(time.Unix(1, 0)) })
	defer stop()
	var failed error
	err = raw.Write(func(fd uintptr) bool {
		code, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_ERROR)
		if err == nil && code != 0 {
			err = os.NewSyscallError("connect", syscall.Errno(code))
		}
		if err == nil {
			_, err = unix.Getpeername(int(fd))
		}
		if errors.Is(err, unix.EINVAL) { // macOS: the attempt failed between the two questions
			if code, optErr := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_ERROR); optErr == nil && code != 0 {
				err = os.NewSyscallError("connect", syscall.Errno(code))
			}
		}
		if errors.Is(err, unix.ENOTCONN) {
			return false // still connecting
		}
		failed = err
		return true
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err = errors.Join(err, failed); err != nil {
		return nil, err
	}
	return net.FileConn(file)
}
