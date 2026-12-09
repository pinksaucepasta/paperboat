package hostruntimecmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
)

// RunPaperboatd is P2's shared paperboatd entry (hostruntimecmd/paperboatd.go). Stub so P6 compiles; removed at
// integration.
func RunPaperboatd(ctx context.Context, platform supervisor.Platform) int {
	<-ctx.Done()
	return 0
}
