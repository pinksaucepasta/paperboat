//go:build windows

package daemoncmd

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// installedHostdTarget: hostd runs inside the host child (pb daemon __host), so its health is paperboatd's admin
// status: running is the host child alive, answering is its work pipe serving. Only an installed computer has one.
func installedHostdTarget() (hostdTarget, error) {
	return hostdTarget{
		installed: func() bool {
			_, err := statedir.ReadInstall()
			return err == nil
		},
		dial: func(ctx context.Context) error {
			status, err := AdminStatus(ctx)
			if err == nil && !status.HostRunning {
				err = errors.New("the Paperboat host process is not running")
			}
			return err
		},
		ask: func(ctx context.Context) (string, error) {
			status, err := AdminStatus(ctx)
			if err == nil && !status.HostReady {
				err = errors.New("the Paperboat host process is not ready")
			}
			return status.Version, err
		},
	}, nil
}
