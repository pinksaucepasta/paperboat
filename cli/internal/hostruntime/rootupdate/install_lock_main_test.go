package rootupdate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// TestMain points statedir at this test binary's own root: the machine install
// lock is then a file beside the run directory there (on Windows, a Global
// object named for that root), so no test here needs root for /run or an
// elevated process (installlock's own tests cover the lock itself).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pb-install-lock-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv(localtestroot.EnvName, filepath.Clean(dir)); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
