//go:build !windows

package daemoncmd

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// stubDaemonStatus keeps the status command off this machine's own daemon and host services.
func stubDaemonStatus(t *testing.T) {
	t.Helper()
	oldPaths, oldHost := servicePaths, hostServiceServing
	t.Cleanup(func() { servicePaths, hostServiceServing = oldPaths, oldHost })
	socket := t.TempDir() + "/none.sock"
	servicePaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: socket}, nil }
	hostServiceServing = func(context.Context) bool { return false }
}
