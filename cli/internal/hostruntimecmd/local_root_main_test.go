package hostruntimecmd

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes, and puts the
// install lock in a file of this binary's own: no test reaches /run or, on Windows, the protected pipe only an
// administrator may create (installlock's own tests cover the machine lock).
func TestMain(m *testing.M) {
	runWorkerStopHelper()
	cleanup, err := localtestroot.Isolate()
	if err != nil {
		panic(err)
	}
	restoreLock := installlock.SetForTest(localtestroot.Root())
	code := m.Run()
	restoreLock()
	cleanup()
	os.Exit(code)
}
