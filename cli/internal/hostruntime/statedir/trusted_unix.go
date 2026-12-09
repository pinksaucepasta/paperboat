//go:build linux || darwin

package statedir

import (
	"fmt"
	"os"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func checkTrusted(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !usermode.TrustedOwner(stat.Uid) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not owned by root or is writable by others", path)
	}
	return nil
}
