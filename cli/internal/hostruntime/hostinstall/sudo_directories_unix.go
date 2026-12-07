//go:build darwin || linux

package hostinstall

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/adrg/xdg"
)

var (
	sudoEffectiveUID  = os.Geteuid
	sudoDirectoryUID  = 0
	sudoRootDirectory = func() (string, error) {
		account, err := user.LookupId("0")
		if err != nil {
			return "", err
		}
		return account.HomeDir, nil
	}
)

// UseOwnDirectoriesUnderSudo keeps a pb run through sudo out of the caller's directories. sudo keeps HOME on some
// systems, and an image's /etc/environment names its login user's XDG_CONFIG_HOME, while root's services read only
// root's own: `sudo pb pair` saved root's sign-in under that user and the daemon never found it. Another account's
// XDG directory is dropped; HOME becomes root's unless a different account is the operator, whose files a root
// command such as pb doctor reads through the HOME sudo kept. Call it before anything reads a user directory.
func UseOwnDirectoriesUnderSudo() {
	if invoker, err := strconv.Atoi(os.Getenv("SUDO_UID")); err != nil || invoker == 0 || sudoEffectiveUID() != 0 {
		return
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		if anotherAccountsDirectory(os.Getenv(key)) {
			_ = os.Unsetenv(key)
		}
	}
	if operator, err := RecordedOperatorUID(); (err != nil || operator == sudoDirectoryUID) && anotherAccountsDirectory(os.Getenv("HOME")) {
		if home, err := sudoRootDirectory(); err == nil && home != "" {
			_ = os.Setenv("HOME", home)
		}
	}
	xdg.Reload()
}

// anotherAccountsDirectory reports that path, or the nearest directory above it that exists, is not root's.
func anotherAccountsDirectory(path string) bool {
	for filepath.IsAbs(path) {
		if info, err := os.Stat(path); err == nil {
			stat, ok := info.Sys().(*syscall.Stat_t)
			return ok && int(stat.Uid) != sudoDirectoryUID
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	return false
}
