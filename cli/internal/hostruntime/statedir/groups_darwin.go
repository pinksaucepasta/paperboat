package statedir

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// setLoginGroups is libc initgroups(3) without cgo: the kernel's initgroups call (SYS_INITGROUPS) takes at most
// NGROUPS (16) groups and records uid as the group-membership uid, so membership beyond those 16 is resolved by
// the system (opendirectoryd), as login and su leave it. setgroups(2) would instead opt the process out of that
// resolution and cut the user's groups at 16.
func setLoginGroups(groups []int, uid int) error {
	const ngroups = 16
	if len(groups) > ngroups {
		groups = groups[:ngroups]
	}
	list := make([]uint32, len(groups))
	for i, group := range groups {
		list[i] = uint32(group)
	}
	if _, _, errno := syscall.Syscall(unix.SYS_INITGROUPS, uintptr(len(list)), uintptr(unsafe.Pointer(&list[0])), uintptr(uid)); errno != 0 {
		return errno
	}
	return nil
}
