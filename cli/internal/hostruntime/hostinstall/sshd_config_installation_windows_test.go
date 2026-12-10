//go:build windows

package hostinstall

import (
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// Restored from main 15fc66e584 (install_windows_test.go TestWindowsSSHServiceSetPreservesUnifiedInstallation) onto
// the one-service design: install, repair and uninstall all name PaperboatSshd through windowsSSHDConfig, so it must
// run the installed pb.exe (RemoveServiceOwned removes only a service whose image is that file) and keep its host keys
// and authorized keys in the machine's state root, where a reinstall finds them again.
func TestWindowsSSHDConfigRunsTheInstalledBinaryWithTheMachineState(t *testing.T) {
	const owner = "S-1-5-21-1-2-3-1001"
	config := windowsSSHDConfig(owner)
	if config.ServiceName != windowsopenssh.ServiceName || config.ServiceSID != windowsopenssh.ServiceSID(windowsopenssh.ServiceName) {
		t.Fatalf("service %q with SID %q", config.ServiceName, config.ServiceSID)
	}
	if config.ServiceExecutable != WindowsBinaryPath() {
		t.Fatalf("PaperboatSshd runs %q, want the installed %q", config.ServiceExecutable, WindowsBinaryPath())
	}
	if want := filepath.Join(statedir.Base(), "ssh"); config.StateRoot != want {
		t.Fatalf("SSH state root %q, want %q", config.StateRoot, want)
	}
	if config.OwnerSID != owner {
		t.Fatalf("SSH key owner %q, want the login user %q", config.OwnerSID, owner)
	}
	if !filepath.IsAbs(config.InstallRoot) || filepath.Base(config.InstallRoot) != "OpenSSH" {
		t.Fatalf("OpenSSH install root %q", config.InstallRoot)
	}
}
