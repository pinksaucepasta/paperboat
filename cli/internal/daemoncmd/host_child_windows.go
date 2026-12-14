//go:build windows

package daemoncmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Microsoft/go-winio"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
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

// supervisorDisconnected: paperboatd's closePipe disconnects its end, which the child's read sees as
// ERROR_PIPE_NOT_CONNECTED, not EOF.
func supervisorDisconnected(err error) bool { return errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) }

func dialWorkSocket(ctx context.Context, address string) (net.Conn, error) {
	timeout := time.Second
	return winio.DialPipe(address, &timeout)
}

// hostChildHostdSocket is hostd's private lifecycle pipe for this run: the login user's SID and a random part, so
// another account cannot create the name first and keep the host child restarting. The pipe's ACL admits only that
// SID and clients check the server's owner (hostdproto); the worker gets the name with --socket.
func hostChildHostdSocket(string) (string, error) {
	sid, err := hostdOwnerSID()
	if err != nil {
		return "", err
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("naming hostd's pipe failed: %w", err)
	}
	return `\\.\pipe\paperboat-hostd-` + sid + "-" + hex.EncodeToString(suffix[:]), nil
}

// hostdOwnerSID is the login user's SID: hostd's pipe must be served by that account.
func hostdOwnerSID() (string, error) { return localdaemon.CurrentUserSID() }

// hostdHandsOver: after paperboatd's "retire", this host child (in a job of its own) serves until the next one takes over.
const hostdHandsOver = true

// hostdEndpoint: Windows hostd serves the per-run pipe it was given; its handover pipe is recorded in its state dir.
func hostdEndpoint(socket string) string { return socket }
