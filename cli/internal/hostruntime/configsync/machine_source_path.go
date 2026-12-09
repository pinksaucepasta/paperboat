package configsync

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// DefaultMachineSourcePath is the single authoritative configuration file for this machine, in statedir.ConfigDir().
func DefaultMachineSourcePath() (string, error) {
	return filepath.Join(statedir.ConfigDir(), "config-sync.jsonc"), nil
}
