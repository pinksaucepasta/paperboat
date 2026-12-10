//go:build darwin || linux

package hostservice

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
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

var (
	childChannelOnce sync.Once
	childChannel     *net.UnixConn
	childChannelErr  error
	childChannelMu   sync.Mutex
)

// ErrNoSupervisor means this process was not started by paperboatd with a channel (user mode, a test, a manual run).
var ErrNoSupervisor = errors.New("this process has no channel to the Paperboat service")

// supervisorChannel opens the channel paperboatd gave this host child (fd 3) once.
func supervisorChannel() (*net.UnixConn, error) {
	childChannelOnce.Do(func() {
		if os.Getenv(SupervisorFDEnv) != strconv.Itoa(SupervisorFD) {
			childChannelErr = ErrNoSupervisor
			return
		}
		file := os.NewFile(SupervisorFD, "paperboatd-channel")
		connection, err := net.FileConn(file)
		file.Close()
		if err != nil {
			childChannelErr = fmt.Errorf("%w: %v", ErrNoSupervisor, err)
			return
		}
		unix, ok := connection.(*net.UnixConn)
		if !ok {
			connection.Close()
			childChannelErr = ErrNoSupervisor
			return
		}
		childChannel = unix
	})
	return childChannel, childChannelErr
}

// NotifySupervisorReady tells paperboatd the host child's work socket listens (AMENDMENT 1 A1). P3 calls it.
func NotifySupervisorReady() error {
	channel, err := supervisorChannel()
	if err != nil {
		return err
	}
	childChannelMu.Lock()
	defer childChannelMu.Unlock()
	_, err = channel.Write([]byte("ready\n"))
	return err
}

// SupervisorGone is closed when paperboatd's end of the channel closes (paperboatd stopped this child or died):
// the host child must then exit (AMENDMENT 1 A1). P3 watches it. Without a channel it never closes.
func SupervisorGone() <-chan struct{} {
	gone := make(chan struct{})
	channel, err := supervisorChannel()
	if err != nil {
		return gone
	}
	go func() {
		buffer := make([]byte, 16)
		for {
			if _, err := channel.Read(buffer); err != nil {
				close(gone)
				return
			}
		}
	}()
	return gone
}
