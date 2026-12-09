//go:build !windows

package daemonrpc

import (
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func defaultSocketAddress() string {
	// A root process (paperboatd) never takes the socket from its environment.
	if endpoint := statedir.UserOverride("PAPERBOAT_DAEMON_SOCK"); endpoint != "" {
		return endpoint
	}
	return canonicalSocketAddress()
}

// canonicalSocketAddress sits next to the work socket (statedir.WorkSocket's directory, owned by the login user):
// the host child serves it as the login user and root reaches it too. It follows no login session or TMPDIR, so
// the daemon, the CLI over SSH and paperboatd all name the same socket.
func canonicalSocketAddress() string {
	paths, err := localapi.CurrentPaths(os.Geteuid())
	if err != nil {
		return ""
	}
	return filepath.Join(paths.RuntimeRoot, "daemon.sock")
}
