//go:build windows

package daemoncmd

import (
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// runWindowsSSHService is PaperboatSshd's service host (unchanged role). The login user's SID comes from the
// SYSTEM-only install record.
func runWindowsSSHService() error {
	install, err := statedir.ReadInstall()
	if err != nil {
		return err
	}
	ssh := windowsopenssh.DefaultConfig(nil)
	name := windowsopenssh.ServiceName
	ssh.ServiceName = name
	ssh.OwnerSID = install.SID
	ssh.StateRoot = filepath.Join(statedir.Base(), "ssh")
	ssh.ServiceExecutable = hostinstall.WindowsBinaryPath()
	return windowsopenssh.RunServiceHost(name, filepath.Join(ssh.InstallRoot, "sshd.exe"), filepath.Join(ssh.StateRoot, "sshd_config"), install.SID)
}
