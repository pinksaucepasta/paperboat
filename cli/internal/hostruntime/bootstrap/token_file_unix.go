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
	// reason to refuse: either could plant a token that enrolls this machine into their account. Under sudo the
	// file must be the caller's own: root reading a file the caller cannot (a root-only secret) would send it on.
	if invoker, ok := sudoInvoker(); ok {
		if stat.Uid != invoker {
			return "under sudo it must be your own file"
		}
	} else if int(stat.Uid) != tokenEUID() && stat.Uid != 0 {
		return "it belongs to another account"
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "other accounts can change it (chmod go-w)"
	}
	return ""
}

var tokenEUID = os.Geteuid // tests act as root

// sudoInvoker is the account that ran this root pb through sudo.
func sudoInvoker() (uint32, bool) {
	if tokenEUID() != 0 {
		return 0, false
	}
	sudo, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	return uint32(sudo), err == nil && sudo != 0
}

func openTokenFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
