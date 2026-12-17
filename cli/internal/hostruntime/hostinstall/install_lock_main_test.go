package hostinstall

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
)

// TestMain puts the install lock in a file of this test binary's own: no test here needs root for /run or, on
// Windows, an administrator for the protected pipe (installlock's own tests cover that). The menu bar app's files,
// login item and commands are fakes too (isolateTray), whatever a test calls.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pb-install-lock-")
	if err != nil {
		panic(err)
	}
	restore := installlock.SetForTest(dir)
	isolateTray(dir) // install, undo and uninstall tests would otherwise reach the machine's real menu bar app
	code := m.Run()
	restore()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
