//go:build windows

package hostruntimecmd

import (
	"context"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
)

// Stubs of P2's shared paperboatd (hostruntimecmd/paperboatd.go) so P6 compiles on its own branch. L9 removes this
// file at integration; the names and signatures match P2's.

type platformHooks interface {
	prepareRootSide() error
	readInstall() (statedir.Install, error)
	started(ctx context.Context, record statedir.Install) (enrollment []byte, container bool)
	output() (stdout, stderr io.Writer)
}

var _ platformHooks = (*windowsPlatform)(nil)

func RunPaperboatd(ctx context.Context, platform supervisor.Platform) int {
	<-ctx.Done()
	return 0
}
