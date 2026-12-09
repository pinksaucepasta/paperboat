//go:build darwin

package rootupdate

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// securityXattr is where macOS keeps a file's extended access list (chmod +a).
const securityXattr = "com.apple.system.Security"

// hasExtendedACL reports whether path has an extended access list, which may let others write it whatever its mode
// says. Any answer other than "no such attribute" counts as one. A process that is not root is refused the attribute
// (EPERM) and cannot tell; only tests run openSupplied without root (ApplySupplied needs the root daemon).
func hasExtendedACL(path string) bool {
	size, err := unix.Getxattr(path, securityXattr, nil)
	switch {
	case err == nil:
		return size > 0
	case errors.Is(err, unix.ENOATTR), errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP):
		return false
	case errors.Is(err, unix.EPERM) && os.Geteuid() != 0:
		return false
	}
	return true
}
