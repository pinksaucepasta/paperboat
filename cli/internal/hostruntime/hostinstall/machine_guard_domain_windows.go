//go:build windows

package hostinstall

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// MachineGuardBrowserDomain finds the browser domain for the machine guard. TODO(l9-p8): the guard runs inside
// paperboatd; this goes with its old install path.
func MachineGuardBrowserDomain(ctx context.Context, controlURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return machineguard.DiscoverBrowserDomain(ctx, controlURL)
}
