//go:build linux || darwin

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// checkUserStateBases refuses a user-mode start whose XDG_STATE_HOME or XDG_RUNTIME_DIR exists but is not a
// directory this account owns: the state (statedir.Base) and the sockets (usermode.RuntimeDir) are created inside
// them, so a link or another account's directory (a shared /tmp) would put them where someone else decides, as
// tailscaled refuses a state directory it does not own. A base that does not exist yet is created by its owner.
func checkUserStateBases(environ func(string) string) error {
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		base := environ(key)
		if !filepath.IsAbs(base) {
			continue
		}
		base = filepath.Clean(base) // "link/" would make Lstat follow the link
		info, err := os.Lstat(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var stat *syscall.Stat_t
		if err == nil {
			stat, _ = info.Sys().(*syscall.Stat_t)
		}
		if err != nil || !info.IsDir() || stat == nil || stat.Uid != uint32(os.Geteuid()) {
			return paperboatdRefusal(key + " " + base + " is not a directory this user owns; point it at one, or unset it")
		}
	}
	return nil
}
