//go:build windows

package localapi

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// WorkPaths is the host child's work pipe (statedir.WorkPipe) and its local state under statedir.RuntimeDir().
func WorkPaths() Paths {
	local := filepath.Join(statedir.RuntimeDir(), "local")
	return Paths{StateRoot: local, RuntimeRoot: filepath.Join(local, "run"), SocketPath: statedir.WorkPipe, LockPath: filepath.Join(local, "daemon.lock")}
}
