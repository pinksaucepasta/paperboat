//go:build darwin || linux

package localapi

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func NewClient(socketPath string, timeout time.Duration) (*Client, error) {
	if !filepath.IsAbs(socketPath) || len(socketPath) > maxUnixSocketPath || timeout <= 0 || timeout > time.Minute {
		return nil, ErrInvalidConfig
	}
	return checkedClient(socketPath, timeout, func(uid int) bool { return uid == 0 || uid == expectedListenerUID() }), nil
}

// NewOwnerClient is NewClient that also refuses a listener not run by uid (its peer credentials), for
// the vault custody handoff, which gives key material to whatever answers the socket.
func NewOwnerClient(socketPath string, timeout time.Duration, uid int) (*Client, error) {
	if !filepath.IsAbs(socketPath) || len(socketPath) > maxUnixSocketPath || timeout <= 0 || timeout > time.Minute || uid < 0 {
		return nil, ErrInvalidConfig
	}
	return checkedClient(socketPath, timeout, func(peer int) bool { return peer == uid }), nil
}

func checkedClient(socketPath string, timeout time.Duration, allowed func(uid int) bool) *Client {
	return newClientWithDial(socketPath, timeout, func(ctx context.Context) (net.Conn, error) {
		connection, err := dialLocal(ctx, socketPath, timeout)
		if err != nil {
			return nil, err
		}
		if peer, err := peerIdentity(connection); err != nil || !allowed(peer.UID) {
			_ = connection.Close()
			return nil, ErrPermission
		}
		return connection, nil
	})
}

// CheckListener refuses a connection to the work socket whose listener is neither root nor the account that
// serves it (CheckListener's caller itself, or the recorded login user when the caller is root): a socket another
// account bound in RunDir()/user never receives this caller's requests.
func CheckListener(connection net.Conn) error {
	if peer, err := peerIdentity(connection); err != nil || peer.UID != 0 && peer.UID != expectedListenerUID() {
		return ErrPermission
	}
	return nil
}

// dialTrusted is dialLocal to a listener CheckListener accepts.
func dialTrusted(ctx context.Context, socketPath string, timeout time.Duration) (net.Conn, error) {
	connection, err := dialLocal(ctx, socketPath, timeout)
	if err != nil {
		return nil, err
	}
	if err := CheckListener(connection); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}

// expectedListenerUID is the work socket's rightful listener; a variable for tests.
var expectedListenerUID = func() int {
	if os.Geteuid() != 0 || usermode.Enabled() {
		return os.Geteuid()
	}
	record, err := statedir.ReadInstall()
	if err != nil {
		return -1
	}
	return record.UID
}

func dialLocal(ctx context.Context, socketPath string, timeout time.Duration) (net.Conn, error) {
	return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "unix", socketPath)
}
