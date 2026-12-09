//go:build linux || darwin

package sessionowner

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"syscall"
)

func validateDescriptorCustody(_ string, info os.FileInfo, _ Descriptor) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	// The sessions catalog is the login user's own state (pb daemon __sessions writes it as that user).
	if !ok || !usermode.TrustedOwner(stat.Uid) && stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
		return ErrInvalid
	}
	return nil
}
