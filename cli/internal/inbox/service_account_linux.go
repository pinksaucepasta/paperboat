//go:build linux

package inbox

import (
	"os/user"
	"strconv"
)

// serviceAccountName is the runtime account a container install's hostd runs as (hostruntimecmd ensureRuntimeUser).
const serviceAccountName = "paperboat"

var lookupServiceAccount = func() (*user.User, error) { return user.Lookup(serviceAccountName) }

func isServiceAccountUID(uid uint32) bool {
	account, err := lookupServiceAccount()
	if err != nil {
		return false
	}
	id, err := strconv.ParseUint(account.Uid, 10, 32)
	return err == nil && id != 0 && uint32(id) == uid
}
