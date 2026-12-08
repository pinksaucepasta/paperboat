//go:build !windows

package reporting

import "syscall"

func platformErrnoCause(syscall.Errno) string { return "system_error" }
