package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes, and puts the
// install lock in a file of this binary's own: no test reaches /run or, on Windows, the protected pipe only an
// administrator may create (installlock's own tests cover the machine lock).
func TestMain(m *testing.M) {
	runWorkerStopHelper()
	dir, err := os.MkdirTemp("", "pb-local-root-")
	if err != nil {
		panic(err)
	}
	if dir, err = filepath.Abs(dir); err != nil {
		panic(err)
	}
	dir = filepath.Clean(dir)
	if err := os.Setenv(localtestroot.EnvName, dir); err != nil {
		panic(err)
	}
	restoreLock := installlock.SetForTest(dir)
	code := m.Run()
	restoreLock()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
