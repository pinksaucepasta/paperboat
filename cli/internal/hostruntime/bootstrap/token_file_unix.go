//go:build !windows

package bootstrap

import (
	"os"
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
	if int(stat.Uid) != os.Geteuid() && stat.Uid != 0 {
		return "it belongs to another account"
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "other accounts can change it (chmod go-w)"
	}
	return ""
}
