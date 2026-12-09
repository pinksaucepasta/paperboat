package hostruntimecmd

import (
	"errors"
	"runtime"
)

// ErrSystemCommandNotWritable is a machine without systemd whose system command directory this account cannot write,
// even with sudo. Pairing and pb daemon run from wherever pb is, so only an explicit pb install needs that copy.
var ErrSystemCommandNotWritable = errors.New("the system pb command needs root or sudo")

// ServiceInstallFix is the command that brings back a background service that is not installed. Without systemd
// (a container) there is no service to install: a service install would start a bare daemon with no supervisor,
// host service or ssh, so the fix is `pb daemon start`, which starts the whole machine as this user.
func ServiceInstallFix() string {
	if NoSystemd() {
		return "pb daemon start"
	}
	if runtime.GOOS == "windows" {
		return "pb install (from a terminal opened with Run as administrator)"
	}
	return "sudo pb install"
}
