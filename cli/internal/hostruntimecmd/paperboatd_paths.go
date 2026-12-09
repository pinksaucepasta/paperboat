package hostruntimecmd

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// ForegroundDiagnosticsDirectory is where paperboatd keeps its own diagnostics, under the state directory.
func ForegroundDiagnosticsDirectory() string { return filepath.Join(statedir.LogDir(), "diagnostics") }
