//go:build linux || darwin

package adminapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// ErrUntrustedServer means the admin socket is not served by root (or, in user mode, by this account). Nothing was sent.
var ErrUntrustedServer = errors.New("refusing the Paperboat admin socket: it is not served by root")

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
