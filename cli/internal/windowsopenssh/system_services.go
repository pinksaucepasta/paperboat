package windowsopenssh

import "strings"

// systemServices are the OpenSSH package's own services. Its installer re-points an existing sshd service at its own
// binary, starts it and sets ssh-agent to start automatically; the administrator's firewall rule names the System32
// binary, so SSH on port 22 would then time out on a Public network. Paperboat's sshd listens on loopback only, so the
// package install must leave these services as it found them.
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
