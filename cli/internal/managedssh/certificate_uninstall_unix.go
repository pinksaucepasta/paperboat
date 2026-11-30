//go:build !windows

package managedssh

import (
	"os"
	"syscall"
)

func certificateDirectoryOwnedBy(_ string, info os.FileInfo, ownerUID uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == ownerUID
}
