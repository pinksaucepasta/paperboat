package statedir

import "syscall"

func setLoginGroups(groups []int, _ int) error { return syscall.Setgroups(groups) }
