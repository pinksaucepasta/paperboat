//go:build windows

package rootupdate

import (
	"context"
	"net"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/pipeauth"
)

// workPipe names the login user's work pipe: statedir.WorkPipe (a test seam).
var workPipe = statedir.WorkPipe

// dialWork reaches the host child's work pipe only when the login user owns it and serves it, as paperboatd's other
// work-pipe clients do (workClient).
func dialWork(ctx context.Context, owner string) (net.Conn, error) {
	return pipeauth.DialServedBy(ctx, workPipe(owner), owner)
}
