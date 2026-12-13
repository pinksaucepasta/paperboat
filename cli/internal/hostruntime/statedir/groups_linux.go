package statedir

import "syscall"

// maxCredentialGroups is Linux NGROUPS_MAX.
const maxCredentialGroups = 65536

func setLoginGroups(record Install) error { return syscall.Setgroups(supplementaryGroups(record)) }
