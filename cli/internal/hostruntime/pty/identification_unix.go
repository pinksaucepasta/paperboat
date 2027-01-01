//go:build darwin || linux

package pty

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Identification queries the foreground process group, rather than assuming
// that the shell originally launched by the adapter still owns the terminal.
func (p *Process) Identification() Identification {
	select {
	case <-p.done:
		return Identification{}
	default:
	}
	connection, err := p.file.SyscallConn()
	if err != nil {
		return Identification{}
	}
	var result Identification
	// Control holds the file descriptor open during the query, including when
	// CloseIO runs concurrently. Never query a descriptor returned by File.Fd:
	// closing and reusing that descriptor could identify an unrelated terminal.
	if err := connection.Control(func(fd uintptr) {
		group, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
		if err != nil || group <= 0 {
			return
		}
		snapshot := identifyForeground(group)
		// Discard a snapshot taken across a foreground-job transition.
		current, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
		if err == nil && current == group {
			result = snapshot
		}
	}); err != nil {
		return Identification{}
	}
	return result
}

// ForegroundGroup is the foreground process group, 0 when it is the shell itself or cannot be read.
func (p *Process) ForegroundGroup() int {
	connection, err := p.file.SyscallConn()
	if err != nil {
		return 0
	}
	group := 0
	if connection.Control(func(fd uintptr) { group, _ = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP) }) != nil || group <= 1 || group == p.cmd.Process.Pid {
		return 0
	}
	return group
}

// GroupEnded reports whether no process of the group is left.
func (p *Process) GroupEnded(group int) bool {
	return group > 1 && errors.Is(unix.Kill(-group, 0), unix.ESRCH)
}
