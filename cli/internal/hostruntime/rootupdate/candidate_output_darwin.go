package rootupdate

import (
	"context"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// readCandidateOutput is the tail of paperboatd's launchd log, which the host child's output goes to too
// (PaperboatdLaunchdPlistText's StandardOutPath, set by hostinstall's unitText).
func readCandidateOutput(context.Context) ([]byte, error) {
	return readFileTail(filepath.Join(statedir.RootDir(), "paperboatd.log"), maxCandidateRead)
}
