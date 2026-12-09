//go:build darwin

package adminapi

import (
	"os/user"
	"slices"
	"strconv"
)

// platformInAdminGroup: on macOS a member of the admin group is an administrator (contract P4), as the system
// itself treats it for administrative changes.
func platformInAdminGroup(uid int) bool {
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return false
	}
	group, err := user.LookupGroup("admin")
	if err != nil {
		return false
	}
	groups, err := account.GroupIds()
	if err != nil {
		return false
	}
	return slices.Contains(groups, group.Gid)
}
