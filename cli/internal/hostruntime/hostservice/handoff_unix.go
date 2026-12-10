//go:build darwin || linux

package hostservice

import (
	"net"
	"os"
	"syscall"
)

// SupervisorFDEnv names the descriptor (always 3) on which paperboatd gives the host child its pipe (AMENDMENT 1
// A1): the child writes "ready\n" once its work socket listens and exits when the pipe reads EOF. Root work the
// host child needs (keep-awake) goes over the admin socket (adminapi.OpKeepAwake).
const SupervisorFDEnv = "PAPERBOAT_SUPERVISOR_FD"

// SupervisorFD is the descriptor number the channel has in the host child (the first of exec.Cmd.ExtraFiles).
const SupervisorFD = 3

// NewChannel returns paperboatd's end and the end to pass to the host child as its ExtraFiles[0]. Both are
// close-on-exec in this process; exec.Cmd clears the flag on the child's copy.
func NewChannel() (parent *net.UnixConn, child *os.File, err error) {
	fds, err := socketpair()
	if err != nil {
		return nil, nil, err
	}
	parentFile := os.NewFile(uintptr(fds[0]), "paperboatd-channel")
	defer parentFile.Close()
	connection, err := net.FileConn(parentFile)
	if err != nil {
		syscall.Close(fds[1])
		return nil, nil, err
	}
	return connection.(*net.UnixConn), os.NewFile(uintptr(fds[1]), "paperboatd-channel-child"), nil
}

func socketpair() ([2]int, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return fds, err
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	return fds, nil
}
