package localdaemon

import service "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"

// containerRoot is always empty on macOS: launchd runs every machine.
func containerRoot(string) string { return "" }

// daemonController is only reached for a Linux declaration; macOS uses launchd.
func daemonController(runner service.Runner, unit, _ string) service.NativeLifecycleController {
	return service.SystemdController{Runner: runner, Unit: unit}
}
