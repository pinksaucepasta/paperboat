//go:build darwin || linux

package inbox

import (
	"os"
	"syscall"
)

var currentEUID = os.Geteuid

// ownedByCurrentUser accepts only a directory the caller owns.
func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(currentEUID())
}
