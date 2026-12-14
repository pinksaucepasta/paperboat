//go:build linux || darwin

package daemoncmd

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// supervisorPipe is fd 3 when paperboatd passed one (a pipe or socket); nil otherwise.
func supervisorPipe() *os.File { return supervisorFile(3) }

// supervisorDisconnected: a Unix pipe ends at EOF only.
func supervisorDisconnected(error) bool { return false }

func supervisorFile(fd int) *os.File {
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil
	}
	if kind := stat.Mode & syscall.S_IFMT; kind != syscall.S_IFIFO && kind != syscall.S_IFSOCK {
		return nil
	}
	syscall.CloseOnExec(fd) // the worker and terminals never inherit it
	// exec hands it over blocking; non-blocking makes os.NewFile pollable, so Close ends runSupervisorPipe's read.
	if err := syscall.SetNonblock(fd, true); err != nil {
		return nil
	}
	return os.NewFile(uintptr(fd), "paperboat-supervisor")
}

func dialWorkSocket(ctx context.Context, address string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", address)
}

// hostChildHostdSocket is hostd's private lifecycle socket inside the host child's own runtime directory.
func hostChildHostdSocket(hostdDir string) (string, error) {
	return filepath.Join(hostdDir, "hostd.sock"), nil
}

// hostdHandsOver: after paperboatd restarts, this host child's hostd serves on until the next one takes its listeners.
const hostdHandsOver = true

// hostdEndpoint is the lifecycle socket of the hostd generation in this host child (its own, per process).
func hostdEndpoint(socket string) string { return hostruntimecmd.HostdPrivateSocket(socket) }
