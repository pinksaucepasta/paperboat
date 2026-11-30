//go:build !windows

package daemoncmd

import (
	"context"
	"errors"
	"net"
	"os"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// installedHostdTarget: a computer without the native installation (no executable slot for this account) has no host
// service. The check connects instead of looking for the socket file, which a stopped hostd leaves behind
// (RuntimeDirectoryPreserve).
func installedHostdTarget() (hostdTarget, error) {
	layout, err := service.UserLayout(runtime.GOOS, os.Getuid())
	if err != nil {
		return hostdTarget{}, err
	}
	return hostdTarget{
		installed: func() bool {
			_, err := os.Stat(layout.Binary)
			return !errors.Is(err, os.ErrNotExist)
		},
		dial: func(ctx context.Context) error {
			connection, err := (&net.Dialer{}).DialContext(ctx, "unix", layout.HostdSocket)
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
