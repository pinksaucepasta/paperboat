//go:build linux || darwin

package daemoncmd

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// supervisorPipe is fd 3 when paperboatd passed one (a pipe or socket); nil otherwise.
func supervisorPipe() *os.File {
	var stat syscall.Stat_t
	if err := syscall.Fstat(3, &stat); err != nil {
		return nil
	}
	if kind := stat.Mode & syscall.S_IFMT; kind != syscall.S_IFIFO && kind != syscall.S_IFSOCK {
		return nil
	}
	syscall.CloseOnExec(3) // the worker and terminals never inherit it
	return os.NewFile(3, "paperboat-supervisor")
}

func dialWorkSocket(ctx context.Context, address string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", address)
}

// startSessionsDetached runs `pb daemon __sessions` in its own session, so it outlives the host child; it returns
// once started (exit 3 later means one already runs).
func startSessionsDetached(_ context.Context, executable string) error {
	command := exec.Command(executable, "daemon", "__sessions")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devnull.Close()
	command.Stdin, command.Stdout, command.Stderr = devnull, devnull, devnull
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}

// hostChildHostdSocket is hostd's private lifecycle socket inside the host child's own runtime directory.
func hostChildHostdSocket(hostdDir string) (string, error) {
	return filepath.Join(hostdDir, "hostd.sock"), nil
}

// hostdOwnerSID is the account a hostd client checks the server against: Windows only.
func hostdOwnerSID() (string, error) { return "", nil }
