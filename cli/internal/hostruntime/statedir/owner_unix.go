//go:build linux || darwin

package statedir

import (
	"os"
	"syscall"
)

func ownedByCaller(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
