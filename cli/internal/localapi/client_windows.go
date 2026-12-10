//go:build windows

package localapi

import (
	"context"
	"net"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/pipeauth"
)

var dialTrustedLocalPipe = dialWorkPipe

// dialWorkPipe connects to the host child's work pipe. The login user requires a pipe it created itself. An
// elevated caller (an administrator terminal, or paperboatd as SYSTEM) is another account: it requires the pipe to
// be owned by the login user named in the root-only install record (review item 11: a squatted pipe is refused
// before anything is sent).
func dialWorkPipe(ctx context.Context, path string) (net.Conn, error) {
	if statedir.Privileged() {
		if record, err := statedir.ReadInstall(); err == nil && record.SID != "" {
			if self, err := currentUserSID(); err == nil && self != record.SID {
				return pipeauth.DialOwnedBy(ctx, path, record.SID)
			}
		}
	}
	return pipeauth.DialCurrentUser(ctx, path)
}

// NewClient connects to the same HTTP/1.1 local API contract as Unix, using
// a byte-mode local named pipe. A pipe name is not a network address: the
// server DACL and client-token verification are the authorization boundary.
func NewClient(socketPath string, timeout time.Duration) (*Client, error) {
	if !validPipePath(socketPath) || timeout <= 0 || timeout > time.Minute {
		return nil, ErrInvalidConfig
	}
	return newClient(socketPath, timeout), nil
}

func dialLocal(ctx context.Context, socketPath string, timeout time.Duration) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return dialTrustedLocalPipe(dialCtx, socketPath)
}

func validPipePath(path string) bool {
	const prefix = `\\.\pipe\`
	if !strings.HasPrefix(strings.ToLower(path), prefix) || len(path) <= len(prefix) || len(path) > 256 {
		return false
	}
	return !strings.ContainsAny(path[len(prefix):], "/\\:*?\"<>|\x00\r\n")
}

// NewClientServedBy is a client for paperboatd (LocalSystem): the pipe must be owned and served by ownerSID, the
// login user from the root-only install record (pipeauth.DialServedBy).
func NewClientServedBy(socketPath, ownerSID string, timeout time.Duration) (*Client, error) {
	if !validPipePath(socketPath) || timeout <= 0 || timeout > time.Minute {
		return nil, ErrInvalidConfig
	}
	return newClientWithDial(socketPath, timeout, func(callCtx context.Context) (net.Conn, error) {
		dialCtx, cancel := context.WithTimeout(callCtx, timeout)
		defer cancel()
		return pipeauth.DialServedBy(dialCtx, socketPath, ownerSID)
	}), nil
}

// ReadSystemOwnerSnapshot is the privileged updater's read-only readiness
// probe. The owner comes from its protected installation configuration.
func ReadSystemOwnerSnapshot(ctx context.Context, socketPath, ownerSID string, timeout time.Duration) (Snapshot, error) {
	if ctx == nil || !validPipePath(socketPath) || timeout <= 0 || timeout > time.Minute {
		return Snapshot{}, ErrInvalidConfig
	}
	client := newClientWithDial(socketPath, timeout, func(callCtx context.Context) (net.Conn, error) {
		dialCtx, cancel := context.WithTimeout(callCtx, timeout)
		defer cancel()
		return pipeauth.DialSystemOwner(dialCtx, socketPath, ownerSID)
	})
	defer client.http.CloseIdleConnections()
	return client.Snapshot(ctx)
}

// ReadSystemOwnerConnections is the privileged updater's read-only count of the SSH streams and access forwards the
// enrolled user's daemon carries now (the same answer the CLI's update guard reads).
func ReadSystemOwnerConnections(ctx context.Context, socketPath, ownerSID string, timeout time.Duration) (OpenConnections, error) {
	if ctx == nil || !validPipePath(socketPath) || timeout <= 0 || timeout > time.Minute {
		return OpenConnections{}, ErrInvalidConfig
	}
	client := newClientWithDial(socketPath, timeout, func(callCtx context.Context) (net.Conn, error) {
		dialCtx, cancel := context.WithTimeout(callCtx, timeout)
		defer cancel()
		return pipeauth.DialSystemOwner(dialCtx, socketPath, ownerSID)
	})
	defer client.http.CloseIdleConnections()
	return client.OpenConnections(ctx)
}
