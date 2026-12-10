package hostruntimecmd

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes.
func TestMain(m *testing.M) {
	runWorkerStopHelper()
	cleanup, err := localtestroot.Isolate()
	if err != nil {
		panic(err)
	}
	// The install lock in a file of this binary's own: no test reaches /run or, on Windows, a Global object.
	lockDir, err := os.MkdirTemp("", "pb-install-lock-")
	if err != nil {
		panic(err)
	}
	restoreLock := installlock.SetForTest(lockDir)
	code := m.Run()
	restoreLock()
	_ = os.RemoveAll(lockDir)
	cleanup()
	os.Exit(code)
}
