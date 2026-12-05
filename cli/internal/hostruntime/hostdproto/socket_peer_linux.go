package hostdproto

import (
	"net"

	"golang.org/x/sys/unix"
)

// socketPeer is the process at the other end of connection (SO_PEERCRED).
func socketPeer(connection *net.UnixConn) (pid, uid int, err error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *unix.Ucred
	var optionErr error
	if err := raw.Control(func(fd uintptr) { cred, optionErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return 0, 0, err
	}
	if optionErr != nil {
		return 0, 0, optionErr
	}
	return int(cred.Pid), int(cred.Uid), nil
}
