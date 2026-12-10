//go:build !windows

package installlock

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// tryMachine locks the file beside the run directory, in a root-only directory that always exists (/run on Linux,
// /var/run on macOS): never inside statedir.Base() or RunDir(), which a first install creates and uninstall removes.
func tryMachine() (func() error, error) {
	return tryFile(filepath.Join(filepath.Dir(statedir.RunDir()), fileName))
}
