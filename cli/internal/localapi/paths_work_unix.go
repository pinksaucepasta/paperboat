//go:build linux || darwin

package localapi

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// WorkPaths is the host child's work socket and its local state (one-service design): the socket at
// statedir.WorkSocket(), state under statedir.RuntimeDir(). It creates nothing; paperboatd makes RunDir()/user for
// the login user and the host child creates its own state directory.
func WorkPaths() Paths {
	local := filepath.Join(statedir.RuntimeDir(), "local")
	return Paths{StateRoot: local, RuntimeRoot: filepath.Dir(statedir.WorkSocket()), SocketPath: statedir.WorkSocket(), LockPath: filepath.Join(local, "daemon.lock")}
}
