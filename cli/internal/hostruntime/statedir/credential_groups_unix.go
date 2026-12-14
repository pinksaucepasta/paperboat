//go:build linux || darwin

package statedir

import "runtime"

// darwinMaxGroups is macOS's setgroups(2) limit (NGROUPS): more groups fail every child start with EINVAL.
const darwinMaxGroups = 16

// CredentialGroups is the supplementary group list for a child's syscall.Credential: the primary group first, then
// the others, cut to the first 16 on macOS, where an admin account easily has more (Tailscale does the same,
// ssh/tailssh/fwdchild.go fwdCredGroups). A cut group is still reachable through macOS's dynamic group membership
// checks, which do not depend on the process's group list.
func CredentialGroups(gid uint32, groups []uint32) []uint32 {
	list := []uint32{gid}
	for _, group := range groups {
		if group != gid {
			list = append(list, group)
		}
	}
	if runtime.GOOS == "darwin" && len(list) > darwinMaxGroups {
		list = list[:darwinMaxGroups]
	}
	return list
}
