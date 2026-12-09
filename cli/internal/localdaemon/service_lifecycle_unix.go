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
	// Only root may start or stop a system unit: the operator's start and stop go through sudo.
	if config.UID != 0 && serviceRoot(config) == "/" {
		definition.Controller = elevatedController(definition.Controller)
	}
	controller, ok := definition.Controller.(hostservice.NativeLifecycleController)
	if !ok {
		return nil, "", hostservice.ErrUnsupportedPlatform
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

func StartSystemService(ctx context.Context, executable string) error {
	controller, path, err := currentUserLifecycle(executable)
	if err != nil {
		return err
	}
	return startUserService(ctx, controller, path, runtime.GOOS, systemDaemonBinary(), 0)
}

func startUserService(ctx context.Context, controller hostservice.NativeLifecycleController, path, platform, executable string, uid int) error {
	if platform == "darwin" {
		installed, err := darwinServiceInstalled(path, executable, uid)
		if err != nil {
			return err
		}
		if !installed {
			return ErrServiceNotInstalled
		}
		return controller.Start(ctx, path)
	}
	state, err := controller.Inspect(ctx, path)
	if err != nil {
		return err
	}
	if !state.Registered {
		return ErrServiceNotInstalled
	}
	return controller.Start(ctx, path)
}

func StopSystemService(ctx context.Context, executable string) error {
	controller, path, err := currentUserLifecycle(executable)
	if err != nil {
		return err
	}
	state, err := controller.Inspect(ctx, path)
	if err != nil || !state.Registered || !state.Running {
		return err
	}
	return controller.Stop(ctx, path)
}

// sudoRunner runs the service manager's changes with sudo (which asks on the terminal itself) and reads
// without it.
type sudoRunner struct{ hostservice.ExecRunner }

func (r sudoRunner) Run(ctx context.Context, name string, arguments ...string) error {
	return r.ExecRunner.Run(ctx, "sudo", append([]string{"--", name}, arguments...)...)
}

func elevatedController(controller hostservice.Controller) hostservice.Controller {
	switch native := controller.(type) {
	case hostservice.SystemdController:
		native.Runner = sudoRunner{}
		return native
	case hostservice.LaunchdController:
		native.Runner = sudoRunner{}
		return native
	}
	return controller
}
