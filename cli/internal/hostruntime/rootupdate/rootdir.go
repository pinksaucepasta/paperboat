package rootupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// errForeignStateDir refuses update state in a directory that is not the service's own.
var errForeignStateDir = errors.New("the update state directory is not owned by the service")

// checkStateDir is the per-directory custody check (platform file); tests may replace it.
var checkStateDir = platformCheckStateDir

// ensureStateDir creates dir (inside statedir.RootDir()) and proves it and every directory up to RootDir is the
// service's own: owned by root (SYSTEM/Administrators on Windows), not writable by others, not a link. A login user
// who created root/update first would otherwise own every trust file in it (pb.previous, pending.json) and could
// have paperboatd "restore" bytes of their choosing as root (P7 review).
func ensureStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return checkStateChain(dir)
}

// checkStateChain checks dir and every parent up to and including statedir.RootDir() without creating anything.
func checkStateChain(dir string) error {
	root := filepath.Clean(statedir.RootDir())
	dir = filepath.Clean(dir)
	if dir != root && !strings.HasPrefix(dir, root+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s is outside %s", errForeignStateDir, dir, root)
	}
	for {
		if err := checkStateDir(dir); err != nil {
			return err
		}
		if dir == root {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}
