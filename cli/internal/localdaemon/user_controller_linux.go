package localdaemon

import service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"

// containerRoot is the root of the daemon set's declarations on a Linux host without systemd (a container): the
// operator's home. Where systemd runs it is "" and the declarations are system units.
func containerRoot(home string) string {
	if service.SystemdAvailable() {
		return ""
	}
	return home
}

// daemonController is the system unit, or, without systemd, a detached process of the operator started from the
// same declaration: the daemon runs either way.
func daemonController(runner service.Runner, unit, definition string) service.NativeLifecycleController {
	if !service.SystemdAvailable() {
		return service.DetachedController{Definition: definition}
	}
	return service.SystemdController{Runner: runner, Unit: unit}
}
