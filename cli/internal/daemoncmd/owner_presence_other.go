//go:build !windows

package daemoncmd

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// installedHostdOwnerClient reaches this account's hostd with the installation token, which only the
// enrolled user (and root) can read; os.ErrNotExist means no hostd is installed for this account.
func installedHostdOwnerClient(timeout time.Duration) (hostdproto.WorkerControlClient, error) {
	socket, tokenPath, err := installedHostdEndpoint()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(tokenPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	token, err := io.ReadAll(io.LimitReader(file, 4<<10))
	if err != nil {
		return nil, err
	}
	defer clear(token)
	return hostdproto.NewClient(socket, token, timeout, "")
}

// installedHostdEndpoint is the system hostd's socket and token, or, without systemd (a container), the hostd that
// pb daemon --foreground supervises: the system paths never exist there, so pb service stop and start never reached
// it and the machine stayed online after a stop.
func installedHostdEndpoint() (socket, tokenPath string, err error) {
	if hostruntimecmd.NoSystemd() {
		if socket, tokenPath, ok := hostruntimecmd.ForegroundHostdEndpoint(os.Getenv); ok {
			return socket, tokenPath, nil
		}
	}
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		return "", "", err
	}
	return layout.HostdSocket, filepath.Join(hostinstall.RuntimeStateDir(os.Getuid()), "hostd.token"), nil
}
