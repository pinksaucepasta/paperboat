//go:build windows

package hostruntimecmd

import (
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// The elevated OpenSSH setup must use Paperboat's own default service, never
// values a caller supplied: windowsOpenSSHBootstrapConfig overwrites the
// service name, its derived SID, the service executable and the state root,
// while binding the config to the recorded owner SID.
func TestElevatedOpenSSHUsesDefaultService(t *testing.T) {
	const ownerSID = "S-1-5-21-111111111-222222222-333333333-1001"
	base := windowsopenssh.DefaultConfig(nil)
	base.OwnerSID = ownerSID
	base.ServiceName = "ForeignService"
	base.ServiceSID = "S-1-5-80-0-0-0-0-0"
	base.ServiceExecutable = ""
	base.StateRoot = ""
	config := windowsOpenSSHBootstrapConfig(base, "")
	if config.OwnerSID != ownerSID || config.ServiceName != windowsopenssh.ServiceName ||
		config.ServiceSID != windowsopenssh.ServiceSID(config.ServiceName) ||
		config.ServiceExecutable != hostinstall.WindowsBinaryPath() ||
		config.StateRoot != filepath.Join(statedir.Base(), "ssh") {
		t.Fatalf("elevated SSH setup lacks default service config: %+v", config)
	}
}
