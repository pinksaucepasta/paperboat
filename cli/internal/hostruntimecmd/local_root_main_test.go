package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain keeps every test (and re-executed helper) off an installed Paperboat's state and pipes: the test local
// root also puts the install lock file (beside statedir's run dir) inside the test root on Unix.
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
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
