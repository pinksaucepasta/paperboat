package hostinstall

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
)

// TestMain puts the install lock in a file of this test binary's own: no test here needs root for /run or, on
// Windows, an elevated process for the Global object (installlock's own tests cover that).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pb-install-lock-")
	if err != nil {
		panic(err)
	}
	restore := installlock.SetForTest(dir)
	code := m.Run()
	restore()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
