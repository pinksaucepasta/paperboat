//go:build !windows

package rootupdate

import (
	"fmt"
	"os"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// openSupplied opens path without following a final link (O_NOFOLLOW) and without blocking on a pipe (O_NONBLOCK),
// and requires the opened file, not the name, to be owned by root or the daemon's own owner.
func openSupplied(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || !usermode.TrustedOwner(stat.Uid) {
		file.Close()
		return nil, fmt.Errorf("%s is not owned by root", path)
	}
	return file, nil
}
