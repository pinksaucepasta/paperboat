package hostruntimecmd

// ServiceInstallFix is the command that brings back a background service that is not installed. Without systemd
// (a container) there is no service to install: `pb service install` would start a bare daemon with no supervisor,
// host service or ssh, so the fix is `pb daemon start`, which starts the whole machine as this user.
func ServiceInstallFix() string {
	if NoSystemd() {
		return "pb daemon start"
	}
	return "pb service install"
}
