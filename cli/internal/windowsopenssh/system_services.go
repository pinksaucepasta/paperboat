package windowsopenssh

import "strings"

// systemServices are the OpenSSH package's own services. Its installer (winget installs the same MSI) re-points an
// existing sshd service at %ProgramFiles%\OpenSSH\sshd.exe, starts it and sets ssh-agent to start automatically
// (openssh-portable contrib/win32/install/server.wxs: ServiceInstall Name="sshd", Start="install"). The administrator's
// firewall rule names the System32 binary, so port 22 then matched only the installer's Private-only rule and SSH to
// the machine timed out on a Public network (Azure Windows Server 2022, 2026-12-14). Paperboat's own sshd listens on
// loopback only and needs no firewall rule, so the package install must leave these services as it found them.
var systemServices = []string{"sshd", "ssh-agent"}

// serviceState is the part of a service an installer may change and keepServices puts back.
type serviceState struct {
	Image            string
	StartType        uint32
	DelayedAutoStart bool
	Running          bool
}

// serviceRestorePlan says what returns current to before: rewrite the image and start type, stop it, start it.
// A changed image restarts a running service, so the process that runs is the one the image names.
func serviceRestorePlan(before, current serviceState) (update, stop, start bool) {
	imageChanged := !strings.EqualFold(strings.TrimSpace(before.Image), strings.TrimSpace(current.Image))
	update = imageChanged || before.StartType != current.StartType || before.DelayedAutoStart != current.DelayedAutoStart
	restart := imageChanged && current.Running && before.Running
	stop = current.Running && (!before.Running || restart)
	start = before.Running && (!current.Running || restart)
	return update, stop, start
}
