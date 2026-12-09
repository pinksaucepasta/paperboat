//go:build windows

package daemoncmd

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"net"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Microsoft/go-winio"
)

// supervisorPipe is the inherited handle named by PAPERBOAT_SUPERVISOR_HANDLE; nil when paperboatd passed none.
func supervisorPipe() *os.File {
	raw := os.Getenv("PAPERBOAT_SUPERVISOR_HANDLE")
	_ = os.Unsetenv("PAPERBOAT_SUPERVISOR_HANDLE")
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value == 0 {
		return nil
	}
	handle := windows.Handle(value)
	if fileType, err := windows.GetFileType(handle); err != nil || fileType != windows.FILE_TYPE_PIPE {
		return nil
	}
	_ = windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0) // the worker never inherits it
	return os.NewFile(uintptr(handle), "paperboat-supervisor")
}

func dialWorkSocket(ctx context.Context, address string) (net.Conn, error) {
	timeout := time.Second
	return winio.DialPipe(address, &timeout)
}

// startSessionsDetached runs `pb daemon __sessions` outside this process's job, so it outlives the host child.
func startSessionsDetached(_ context.Context, executable string) error {
	command := exec.Command(executable, "daemon", "__sessions")
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB | windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS}
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}

// hostChildHostdSocket is hostd's private lifecycle pipe, named for the login user; the pipe's ACL admits only that
// SID and clients check the server's owner (hostdproto).
func hostChildHostdSocket(string) (string, error) {
	sid, err := hostdOwnerSID()
	if err != nil {
		return "", err
	}
	return `\\.\pipe\paperboat-hostd-` + sid, nil
}

// hostdOwnerSID is the login user's SID: hostd's pipe must be served by that account.
func hostdOwnerSID() (string, error) { return localdaemon.CurrentUserSID() }
