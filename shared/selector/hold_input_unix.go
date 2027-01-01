//go:build !windows

package selector

import (
	"os"

	"golang.org/x/sys/unix"
)

// HoldInput keeps keys typed while pb connects as the raw bytes the terminal sends: a cooked terminal turns
// Enter (CR) into LF, which a Windows target's ConPTY does not take as Enter. Only ISIG stays on so Ctrl-C
// still stops pb. Run takes over when the shell attaches. restore puts the terminal back.
func HoldInput() (restore func()) {
	fd := int(os.Stdin.Fd())
	saved, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return func() {}
	}
	held := *saved
	held.Iflag &^= unix.ICRNL | unix.INLCR | unix.IGNCR | unix.IXON
	held.Lflag &^= unix.ICANON | unix.ECHO
	held.Cc[unix.VMIN], held.Cc[unix.VTIME] = 1, 0
	if unix.IoctlSetTermios(fd, ioctlSetTermios, &held) != nil {
		return func() {}
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, saved) }
}
