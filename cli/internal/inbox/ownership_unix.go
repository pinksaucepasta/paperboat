//go:build darwin || linux

package inbox

import (
	"os"
	"syscall"
)

var currentEUID = os.Geteuid

// ownedByCurrentUser accepts a directory the caller owns, or, for root only, one owned by this install's
// service account (a container's hostd runs as it and owns the Inbox while `docker exec` runs pb as root).
// Any other owner is refused.
func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	euid := currentEUID()
	if stat.Uid == uint32(euid) {
		return true
	}
	return euid == 0 && stat.Uid != 0 && isServiceAccountUID(stat.Uid)
}
