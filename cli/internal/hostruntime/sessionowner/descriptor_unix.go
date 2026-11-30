//go:build linux || darwin

package sessionowner

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"syscall"
)

func validateDescriptorCustody(_ string, info os.FileInfo, _ Descriptor) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !usermode.TrustedOwner(stat.Uid) || info.Mode().Perm()&0022 != 0 {
		return ErrInvalid
	}
	return nil
}
