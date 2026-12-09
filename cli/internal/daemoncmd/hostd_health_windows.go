//go:build windows

package daemoncmd

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// installedHostdTarget: hostd runs inside the host child (pb daemon __host), so its health is paperboatd's admin
// status: running is the host child alive, answering is its work pipe serving. An install record this account may
// not read (root/ is SYSTEM and Administrators only) still means an installed computer.
func installedHostdTarget() (hostdTarget, error) {
	var status adminapi.Status // dial's answer, read by ask in the same attempt: one admin call per attempt
	return hostdTarget{
		installed: func() bool {
			_, err := os.Stat(statedir.InstallFile())
			return err == nil || errors.Is(err, fs.ErrPermission)
		},
		dial: func(ctx context.Context) error {
			var err error
			if status, err = AdminStatus(ctx); err == nil && !status.HostRunning {
				err = errors.New("the Paperboat host process is not running")
			}
			return err
		},
		ask: func(context.Context) (string, error) {
			if !status.HostReady {
				return "", errors.New("the Paperboat host process is not ready")
			}
			return status.Version, nil
		},
	}, nil
}
