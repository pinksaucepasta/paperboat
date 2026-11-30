package localdaemon

import service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"

// userDaemonController is only reached on Linux; macOS uses launchd.
func userDaemonController(runner service.Runner, unit string, uid int, _ string) service.NativeLifecycleController {
	return service.UserSystemdController(runner, unit, uid)
}
