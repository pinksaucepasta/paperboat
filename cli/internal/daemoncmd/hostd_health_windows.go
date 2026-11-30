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

// installedHostdTarget: only a paired installation of this account has a host service. Its installation record is
// readable by the account.
func installedHostdTarget() (hostdTarget, error) {
	absent := hostdTarget{installed: func() bool { return false }}
	sid, err := localdaemon.CurrentUserSID()
	if err != nil {
		return hostdTarget{}, err
	}
	instance, err := hostinstall.WindowsInstanceForSID(sid)
	if err != nil {
		return hostdTarget{}, err
	}
	installed, err := hostinstall.LoadWindowsRuntimeConfigForInstance(instance)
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
