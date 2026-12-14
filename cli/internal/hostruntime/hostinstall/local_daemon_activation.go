//go:build !windows

package hostinstall

import (
	"context"
)

type localDaemonActivation struct {
	Installed bool
	Start     func(context.Context) error
	// Install is nil for a caller that only starts the service (the updater).
	Install   func(context.Context) error
	WaitReady func(context.Context) error
}
