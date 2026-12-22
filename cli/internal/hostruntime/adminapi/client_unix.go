//go:build linux || darwin

package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"golang.org/x/sys/unix"
)

// ErrUntrustedServer means the admin socket is not served by root (or, in user mode, by this account). Nothing was sent.
var ErrUntrustedServer = errors.New("refusing the Paperboat admin socket: it is not served by root")

// OpenLAN asks paperboatd for a socket to one host of this Mac's networks. The answer holds the socket, or the number of the
// error the system gave for it.
func OpenLAN(ctx context.Context, args LANOpenArgs) (*os.File, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	conn, err := dialAdmin(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, errors.New("the admin connection cannot carry a socket")
	}
	if err := writeMessage(conn, Request{Op: OpLANOpen, Args: raw}); err != nil {
		return nil, errors.Join(errors.New("asking the Paperboat service for a network socket failed"), err, ctx.Err())
	}
	data, oob := make([]byte, 4<<10), make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := unixConn.ReadMsgUnix(data, oob)
	if err != nil {
		return nil, errors.Join(errors.New("the Paperboat service gave no network socket"), err, ctx.Err())
	}
	file := receivedFile(oob[:oobn])
	var response Response
	err = readMessage(io.MultiReader(bytes.NewReader(data[:n]), conn), &response, maxSmallMessage)
	if err == nil {
		err = responseError(response)
	}
	var opened LANOpened
	if err == nil && len(response.Result) > 0 {
		err = json.Unmarshal(response.Result, &opened)
	}
	if err == nil && opened.Errno != 0 {
		err = os.NewSyscallError("connect", syscall.Errno(opened.Errno))
	}
	if err == nil && file == nil {
		err = errors.New("the Paperboat service answered without a network socket")
	}
	if err != nil {
		if file != nil {
			err = errors.Join(err, file.Close())
		}
		return nil, err
	}
	return file, nil
}

// receivedFile keeps the one descriptor an answer may carry.
func receivedFile(oob []byte) (file *os.File) {
	messages, _ := unix.ParseSocketControlMessage(oob)
	for _, message := range messages {
		descriptors, _ := unix.ParseUnixRights(&message)
		for _, fd := range descriptors {
			unix.CloseOnExec(fd)
			if file != nil {
				_ = unix.Close(fd)
				continue
			}
			file = os.NewFile(uintptr(fd), "lan-target")
		}
	}
	return file
}

// dialAdmin connects to the admin socket and verifies the server before anything is sent: RunDir and the socket
// are owned by root, and the peer process is root (user mode: this account). A missing socket or one nobody
// listens on is ErrUnavailable.
var dialAdmin = func(ctx context.Context) (net.Conn, error) {
	return dialVerified(ctx, statedir.AdminSocket())
}

func dialVerified(ctx context.Context, path string) (net.Conn, error) {
	for _, item := range []string{filepath.Dir(path), path} {
		info, err := os.Lstat(item)
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(ErrUnavailable, err)
		}
		if err != nil {
			return nil, err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !usermode.TrustedOwner(stat.Uid) || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w (%s)", ErrUntrustedServer, item)
		}
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, errors.Join(ErrUnavailable, err)
		}
		return nil, err
	}
	identity, err := peerOf(conn)
	if err != nil || identity.UID < 0 || !usermode.TrustedOwner(uint32(identity.UID)) {
		return nil, errors.Join(ErrUntrustedServer, err, conn.Close())
	}
	return conn, nil
}
