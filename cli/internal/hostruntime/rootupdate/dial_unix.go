//go:build !windows

package rootupdate

import (
	"context"
	"net"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func dialWork(ctx context.Context, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", statedir.WorkSocket())
}
