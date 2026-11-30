//go:build unix

package identity

import (
	"os"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// writeOptions keeps files owned by the state root's owner when the store was opened with KeepRootOwner, so
// root editing the foreground daemon's state leaves it readable by the runtime user; otherwise the caller owns them.
func (s *Store) writeOptions() atomicfile.Options {
	options := atomicfile.CurrentOwnerOptions(0o600)
	if !s.config.KeepRootOwner {
		return options
	}
	if info, err := os.Lstat(s.config.StateRoot); err == nil {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			options.OwnerUID, options.OwnerGID = int(stat.Uid), int(stat.Gid)
		}
	}
	return options
}
