//go:build windows

package hostinstall

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// ManageWindowsConfigService installs or removes the owner's config sync
// service. The caller must already be elevated.
func ManageWindowsConfigService(ctx context.Context, ownerSID string, install bool) (resultErr error) {
	unlock, err := LockWindowsNativeInstall(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err := unlock(); err != nil {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	definition, err := WindowsConfigServiceDefinition(ownerSID)
	if err != nil {
		return err
	}
	installer, err := service.New(definition)
	if err != nil {
		return err
	}
	if install {
		return installer.Install(ctx)
	}
	return installer.Uninstall(ctx)
}

// WindowsConfigServiceDefinition derives every privileged service field from
// the protected installation belonging to the elevation request owner.
func WindowsConfigServiceDefinition(ownerSID string) (service.Config, error) {
	if !validSID(ownerSID) {
		return service.Config{}, ErrInvalidRequest
	}
	install, err := LoadWindowsRuntimeConfig()
	if err != nil {
		return service.Config{}, err
	}
	return windowsConfigServiceDefinition(install, ownerSID)
}

func windowsConfigServiceDefinition(install WindowsRuntimeConfig, ownerSID string) (service.Config, error) {
	if !validSID(ownerSID) || install.OwnerSID != ownerSID || !install.Committed || install.MachineID == "" {
		return service.Config{}, ErrInvalidRequest
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return service.Config{}, err
	}
	return windowsConfigServiceDefinitionForLayout(layout)
}

func windowsConfigServiceDefinitionForLayout(layout service.Layout) (service.Config, error) {
	return service.Config{Platform: "windows", Kind: service.ConfigKind,
		ConfigRoot: WindowsProgramDataRoot(), Executable: layout.Binary, User: "Paperboat", Group: "Paperboat",
		Arguments:  []string{"daemon", "__runtime-config"},
		Controller: service.WindowsController{}}, nil
}
