package statedir

import "syscall"

func setLoginGroups(record Install) error { return syscall.Setgroups(supplementaryGroups(record)) }
