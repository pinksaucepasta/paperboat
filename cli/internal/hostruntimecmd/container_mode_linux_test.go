//go:build linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// docker exec pb login has no supervisor environment: container mode comes from the supervisor's lock, which a
// probe never creates on a computer that never ran pb daemon --foreground.
func TestContainerModeFollowsTheSupervisorLock(t *testing.T) {
	t.Setenv(usermode.Env, "")
	old := foregroundLockPath
	t.Cleanup(func() { foregroundLockPath = old })
	foregroundLockPath = filepath.Join(t.TempDir(), "supervisor.lock")
	if InContainerMode() {
		t.Fatal("container mode without a supervisor")
	}
	if _, err := os.Lstat(foregroundLockPath); !os.IsNotExist(err) {
		t.Fatalf("the probe created the lock file: %v", err)
	}
	lock, held, err := lockForeground()
	if err != nil || !held || lock == nil {
		t.Fatalf("lock=%v held=%v err=%v", lock, held, err)
	}
	if !InContainerMode() {
		t.Fatal("a running supervisor's container was not seen")
	}
	lock.Close()
	if InContainerMode() {
		t.Fatal("container mode after the supervisor stopped")
	}
}
