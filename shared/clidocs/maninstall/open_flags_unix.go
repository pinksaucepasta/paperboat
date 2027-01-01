//go:build unix

package maninstall

import "syscall"

// manualOpenFlags never blocks on a FIFO and never follows a link swapped in for a manual page.
const manualOpenFlags = syscall.O_NONBLOCK | syscall.O_NOFOLLOW
