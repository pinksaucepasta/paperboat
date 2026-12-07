//go:build windows

package hostruntimecmd

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

type windowsRuntimeInstance struct {
	name   string
	config hostinstall.WindowsRuntimeConfig
	layout service.Layout
}

func resolveWindowsRuntimeInstance(args []string) (windowsRuntimeInstance, error) {
	if len(args) != 0 {
		return windowsRuntimeInstance{}, errors.New("Windows runtime service accepts no --instance flag")
	}
	config, err := hostinstall.LoadWindowsRuntimeConfig()
	if err != nil {
		return windowsRuntimeInstance{}, err
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return windowsRuntimeInstance{}, err
	}
	return windowsRuntimeInstance{config: config, layout: layout}, nil
}

var recordServiceEntryFailure = recordWindowsServiceLaunchFailure

// resolveWindowsServiceInstance is resolveWindowsRuntimeInstance for a service's entry point. Under the service
// manager nobody reads stderr: a service that cannot read its own installation exited and left only "did not respond
// to the start request" (a Windows test VM 2026-11-10). The cause goes to that service's log, which uninstall removes.
func resolveWindowsServiceInstance(serviceName string, args []string) (windowsRuntimeInstance, error) {
	instance, err := resolveWindowsRuntimeInstance(args)
	if err != nil && len(args) == 0 && serviceName != "" {
		recordServiceEntryFailure(serviceName, err)
	}
	return instance, err
}

func currentWindowsRuntimeInstance() (windowsRuntimeInstance, error) {
	return resolveWindowsRuntimeInstance(nil)
}
