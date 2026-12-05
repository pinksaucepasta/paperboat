package hostdproto

import (
	"net"

	"golang.org/x/sys/unix"
)

// socketPeer is the process at the other end of connection (LOCAL_PEERPID, LOCAL_PEERCRED).
func socketPeer(connection *net.UnixConn) (pid, uid int, err error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *unix.Xucred
	var pidErr, credErr error
	if err := raw.Control(func(fd uintptr) {
		pid, pidErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, 0, err
	}
	if pidErr != nil {
		return 0, 0, pidErr
	}
	if credErr != nil {
		return 0, 0, credErr
	}
	return pid, int(cred.Uid), nil
}
