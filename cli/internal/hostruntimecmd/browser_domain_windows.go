//go:build windows

package hostruntimecmd

import (
	"context"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// ConfigureBrowserDomain sets up browser HTTPS through the elevation bridge, which itself runs a pinned copy of pb.exe
// from its protected per-operation directory and removes it once the helper has exited.
func ConfigureBrowserDomain(ctx context.Context, domain string) error {
	owner, err := currentBootstrapSID()
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return runElevatedStep(ctx, os.Stderr, "Setting up browser HTTPS...", elevation.ActionBrowserDomain, BrowserDomainRequest{Owner: owner, Domain: domain}, executable)
}
