//go:build darwin

package runtime

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

// managedSSHSources is the machine guard, which gives the bridge's connections their source addresses.
func managedSSHSources() managedssh.SourceGuard { return &machineguard.SSHSources{} }
