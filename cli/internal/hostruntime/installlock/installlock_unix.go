//go:build !windows

package installlock

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// tryMachine locks the file beside the run directory, in a root-only directory that always exists (/run on Linux,
// /var/run on macOS): never inside statedir.Base() or RunDir(), which a first install creates and uninstall removes.
func tryMachine() (func() error, error) {
	return tryFile(machineFile())
}

func machineFile() string { return filepath.Join(filepath.Dir(statedir.RunDir()), fileName) }

// Remove takes the lock's file away while its holder, an uninstall, still holds it. Who waits for it locks a new one.
func Remove() error {
	path := machineFile()
	if testDir != "" {
		path = filepath.Join(testDir, fileName)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
