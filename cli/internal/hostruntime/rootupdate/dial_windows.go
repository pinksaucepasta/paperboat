//go:build windows

package rootupdate

import (
	"context"
	"net"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/winpipe"
)

func dialWork(ctx context.Context, owner string) (net.Conn, error) {
	return winpipe.Dial(ctx, statedir.WorkPipe, owner)
}
