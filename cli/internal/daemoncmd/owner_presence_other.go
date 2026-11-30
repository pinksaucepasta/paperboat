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
)

// installedHostdOwnerClient reaches this account's hostd with the installation token, which only the
// enrolled user (and root) can read; os.ErrNotExist means no hostd is installed for this account.
func installedHostdOwnerClient(timeout time.Duration) (hostdproto.WorkerControlClient, error) {
	uid := os.Getuid()
	layout, err := service.UserLayout(runtime.GOOS, uid)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filepath.Join(hostinstall.RuntimeStateDir(uid), "hostd.token"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	token, err := io.ReadAll(io.LimitReader(file, 4<<10))
	if err != nil {
		return nil, err
	}
	defer clear(token)
	return hostdproto.NewClient(layout.HostdSocket, token, timeout, "")
}
