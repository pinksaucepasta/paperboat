//go:build linux

package hostruntimecmd

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// docker exec pb login has no supervisor environment: container mode comes from a running paperboatd's admin
// socket, probed without creating anything.
func TestContainerModeFollowsTheAdminSocket(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Setenv(localtestroot.EnvName, t.TempDir())
	oldNoSystemd := NoSystemd
	t.Cleanup(func() { NoSystemd = oldNoSystemd })
	NoSystemd = func() bool { return true }
	if InContainerMode() {
		t.Fatal("container mode without a supervisor")
	}
	if err := os.MkdirAll(filepath.Dir(statedir.AdminSocket()), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", statedir.AdminSocket())
	if err != nil {
		t.Fatal(err)
	}
	if !InContainerMode() {
		t.Fatal("a running supervisor's container was not seen")
	}
	NoSystemd = func() bool { return false }
	if InContainerMode() {
		t.Fatal("a system install's paperboatd counted as container mode")
	}
	NoSystemd = func() bool { return true }
	listener.Close()
	if InContainerMode() {
		t.Fatal("container mode after the supervisor stopped")
	}
}

// The one-per-machine lock is 0600, a file left 0644 included: flock ignores the access mode, so a lock another
// account can open lets it hold LOCK_SH and keep paperboatd from ever starting.
func TestPaperboatdLockIsPrivate(t *testing.T) {
	old := paperboatdLockPath
	t.Cleanup(func() { paperboatdLockPath = old })
	path := filepath.Join(t.TempDir(), "paperboatd.lock")
	paperboatdLockPath = func() string { return path }
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lock, held, err := lockPaperboatd()
	if err != nil || !held {
		t.Fatalf("held=%v err=%v", held, err)
	}
	defer lock.Close()
	if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock mode %v, %v", info.Mode(), err)
	}
	if _, again, err := lockPaperboatd(); err != nil || again {
		t.Fatalf("a second paperboatd took the lock: %v %v", again, err)
	}
}
