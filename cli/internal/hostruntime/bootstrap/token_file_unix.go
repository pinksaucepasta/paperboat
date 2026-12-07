//go:build !windows

package bootstrap

import (
	"os"
	"strconv"
	"syscall"
)

// insecureEnrollmentTokenFile returns why the file is refused, or "".
func insecureEnrollmentTokenFile(_ string, info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || info.Size() == 0 || info.Size() > 512 {
		return tokenFileShape
	}
	// Who may read it is the user's choice; only another account owning it, or being able to change it, is a
	// reason to refuse: either could plant a token that enrolls this machine into their account.
	if int(stat.Uid) != os.Geteuid() && stat.Uid != 0 && !sudoUser(stat.Uid) {
		return "it belongs to another account"
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "other accounts can change it (chmod go-w)"
	}
	return ""
}

// sudoUser reports whether uid is the account that ran this root pb through sudo: its own token file is not another
// account's.
func sudoUser(uid uint32) bool {
	if os.Geteuid() != 0 {
		return false
	}
	sudo, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	return err == nil && sudo != 0 && uint32(sudo) == uid
}
