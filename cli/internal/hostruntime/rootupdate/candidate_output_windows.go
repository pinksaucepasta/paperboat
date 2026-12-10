package rootupdate

import (
	"context"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// readCandidateOutput is the tail of the host child's log, root\logs\host.log (hostruntimecmd's windowsChildLog).
func readCandidateOutput(context.Context) ([]byte, error) {
	return readFileTail(filepath.Join(statedir.RootDir(), "logs", "host.log"), maxCandidateRead)
}
