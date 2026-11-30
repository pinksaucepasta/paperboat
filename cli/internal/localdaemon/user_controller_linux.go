package localdaemon

import service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"

// userDaemonController is the user's systemd manager, or, for a non-root user on a host without systemd (a
// container), a detached process started from the same unit file: the daemon runs either way.
func userDaemonController(runner service.Runner, unit string, uid int, definition string) service.NativeLifecycleController {
	if uid != 0 && !service.SystemdAvailable() {
		return service.DetachedController{Definition: definition}
	}
	return service.UserSystemdController(runner, unit, uid)
}
