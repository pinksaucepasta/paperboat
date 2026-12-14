//go:build !windows

package daemonrpc

import (
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// The daemon socket is in statedir next to the work socket, whatever TMPDIR or the login session say.
func TestDaemonSocketIsInStatedir(t *testing.T) {
	shorttemp.LocalRoot(t)
	t.Setenv("PAPERBOAT_DAEMON_SOCK", "")
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	want := filepath.Join(filepath.Dir(statedir.WorkSocket()), "daemon.sock")
	for _, temp := range []string{"", "/tmp", "/run/user/1000", "relative"} {
		t.Setenv("TMPDIR", temp)
		t.Setenv("XDG_RUNTIME_DIR", temp)
		if got := DefaultSocketAddress(); got != want {
			t.Fatalf("TMPDIR/XDG_RUNTIME_DIR=%q: socket = %q, want %q", temp, got, want)
		}
	}
}
