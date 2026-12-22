//go:build !windows

package agentskill

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByCaller keeps root out of another account's home.
func ownedByCaller(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
