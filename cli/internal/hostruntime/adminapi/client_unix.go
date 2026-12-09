//go:build linux || darwin

package adminapi

import (
	"context"
	"errors"
	"net"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// dialAdmin connects to the admin socket. A missing socket or one nobody listens on is ErrUnavailable.
var dialAdmin = func(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", statedir.AdminSocket())
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, errors.Join(ErrUnavailable, err)
		}
		return nil, err
	}
	return conn, nil
}
