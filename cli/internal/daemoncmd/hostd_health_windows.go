//go:build windows

package daemoncmd

import (
	"context"
	"errors"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/winpipe"
)

// installedHostdTarget: only a paired installation has a host service. Its installation record is readable by the
// operator account.
func installedHostdTarget() (hostdTarget, error) {
	absent := hostdTarget{installed: func() bool { return false }}
	sid, err := localdaemon.CurrentUserSID()
	if err != nil {
		return hostdTarget{}, err
	}
	installed, err := hostinstall.LoadWindowsRuntimeConfig()
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, hostinstall.ErrNotInstalled) {
		return absent, nil
	}
	if err != nil {
		return hostdTarget{}, err
	}
	if installed.EnrollmentPending {
		return absent, nil
	}
	return hostdTarget{
		installed: func() bool { return true },
		dial: func(ctx context.Context) error {
			connection, err := winpipe.Dial(winpipe.AbsentNow(ctx), installed.HostdSocket, sid)
			if err != nil {
				return err
			}
			return connection.Close()
		},
		ask: func(ctx context.Context) (string, error) {
			client, err := installedHostdOwnerClient(hostdAttempt)
			if err != nil {
				return "", err
			}
			return askHostd(ctx, client)
		},
	}, nil
}
