//go:build windows

package daemoncmd

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

func runWindowsSSHService() error {
	config, err := hostinstall.LoadWindowsRuntimeConfig()
	if err != nil {
		return err
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return err
	}
	root := hostinstall.WindowsProgramDataRoot()
	ssh := windowsopenssh.DefaultConfig(nil)
	name := windowsopenssh.ServiceName
	ssh.ServiceName = name
	ssh.OwnerSID = config.OwnerSID
	ssh.StateRoot = filepath.Join(root, "ssh")
	ssh.ServiceExecutable = layout.Binary
	return windowsopenssh.RunServiceHost(name, filepath.Join(ssh.InstallRoot, "sshd.exe"), filepath.Join(ssh.StateRoot, "sshd_config"), config.OwnerSID)
}
