//go:build !darwin

package machineservices

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// GuardLister is nil: only macOS needs the machine guard to list listeners.
func GuardLister() func(context.Context, uint32) ([]machineguard.TCPListener, error) { return nil }
