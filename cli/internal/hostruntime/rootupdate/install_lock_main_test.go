package rootupdate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain points statedir at this test binary's own root and puts the install lock in a file of its own: no test
// here needs root for /run or, on Windows, an administrator for the protected pipe (installlock's own tests cover
// the machine lock).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pb-install-lock-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv(localtestroot.EnvName, filepath.Clean(dir)); err != nil {
		panic(err)
	}
	restore := installlock.SetForTest(dir)
	code := m.Run()
	restore()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
