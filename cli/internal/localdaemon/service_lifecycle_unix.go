//go:build darwin || linux

package localdaemon

import (
	"context"
	"runtime"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// systemDaemonBinary is what the declaration written by root's install step runs, whichever copy of pb asks.
// On macOS that declaration is root's (uid 0).
func systemDaemonBinary() string {
	layout, _ := hostservice.DefaultLayout(runtime.GOOS)
	return layout.Binary
}

func currentUserLifecycle(executable string) (hostservice.NativeLifecycleController, string, error) {
	config, err := currentUserServiceConfig(executable)
	if err != nil {
		return nil, "", err
	}
	definition, err := serviceDefinition(config)
	if err != nil {
		return nil, "", err
	}
	controller, ok := definition.Controller.(hostservice.NativeLifecycleController)
	if !ok {
		return nil, "", hostservice.ErrUnsupportedPlatform
	}
	// Without systemd the daemon is the detached supervisor pb pair/login started from its own unit; nothing installs one.
	if config.Platform == "linux" && containerRoot(config.Home) != "" {
		return controller, daemonDeclarationPath(config.Platform, config.Home, hostservice.PaperboatdSystemdUnit), nil
	}
	installer, err := hostservice.New(definition)
	if err != nil {
		return nil, "", err
	}
	return controller, installer.DefinitionPath(), nil
}

func InspectSystemService(ctx context.Context, executable string) (ServiceState, error) {
	controller, path, err := currentUserLifecycle(executable)
	if err != nil {
		return ServiceState{}, err
	}
	state, err := controller.Inspect(ctx, path)
	if err != nil {
		return ServiceState{}, err
	}
	installed := state.Registered
	if runtime.GOOS == "darwin" {
		installed, err = darwinServiceInstalled(path, systemDaemonBinary(), 0)
	}
	return ServiceState{Installed: installed, Running: state.Running}, err
}
