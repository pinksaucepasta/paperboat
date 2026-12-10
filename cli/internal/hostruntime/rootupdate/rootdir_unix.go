//go:build !windows

package rootupdate

import (
	"fmt"
	"os"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func platformCheckStateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !usermode.TrustedOwner(stat.Uid) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s", errForeignStateDir, dir)
	}
	return nil
}
