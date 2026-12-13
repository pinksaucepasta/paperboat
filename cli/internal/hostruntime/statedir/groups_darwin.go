package statedir

import (
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

// maxCredentialGroups is darwin's NGROUPS: setgroups(2), and so a fork/exec with a Credential, fails with EINVAL
// beyond it. shortcut: a spawned child loses the groups past the first 16 (initgroups cannot run between fork and
// exec); a child that needs them would have to start as root and call setLoginGroups itself.
const maxCredentialGroups = 16

// libcInitgroups is libSystem's initgroups(3), reached with purego (no cgo, as keychain_lock_darwin.go does Security).
var libcInitgroups = sync.OnceValues(func() (func(string, int32) int32, error) {
	libc, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}
	var call func(string, int32) int32
	purego.RegisterLibFunc(&call, libc, "initgroups")
	return call, nil
})

// setLoginGroups is initgroups(3) for the login user: the kernel keeps at most 16 groups in the credential and
// resolves membership beyond them through the system (opendirectoryd), as login and su leave it. setgroups(2)
// would instead opt the process out of that resolution and cut the user's groups at 16.
func setLoginGroups(record Install) error {
	initgroups, err := libcInitgroups()
	if err != nil {
		return err
	}
	if initgroups(record.LoginUser, int32(record.GID)) != 0 {
		return fmt.Errorf("initgroups(3) refused the groups of %s", record.LoginUser)
	}
	return nil
}
