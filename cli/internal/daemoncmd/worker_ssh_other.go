//go:build !windows

package daemoncmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// runLocalDaemon starts the user daemon. The Unix updater service asks the worker for its SSH count itself.
func runLocalDaemon(ctx context.Context, config localdaemon.DaemonConfig) error {
	procdiag.EnableSampling()
	config.PeerDiagnostics = hostdDiagnostics(runtime.GOOS, config.OwnerUID)
	return localdaemon.Run(ctx, config)
}

// hostdDiagnostics asks this account's installed hostd, which runs as the same user, over its own socket with the
// installation's token. A machine without a hostd answers an error.
func hostdDiagnostics(goos string, uid int) procdiag.Peer {
	return func(ctx context.Context, process, item string) (procdiag.Answer, error) {
		layout, err := service.UserLayout(goos, uid)
		if err != nil {
			return procdiag.Answer{}, err
		}
		return socketDiagnostics(ctx, layout.HostdSocket, filepath.Join(hostinstall.RuntimeStateDir(uid), "hostd.token"), process, item)
	}
}

func socketDiagnostics(ctx context.Context, socket, tokenPath, process, item string) (procdiag.Answer, error) {
	file, err := os.Open(tokenPath)
	if err != nil {
		return procdiag.Answer{}, err
	}
	defer file.Close()
	token, err := io.ReadAll(io.LimitReader(file, 4<<10))
	if err != nil {
		return procdiag.Answer{}, err
	}
	defer clear(token)
	client, err := hostdproto.NewClient(socket, token, peerDiagnosticsTimeout, "")
	if err != nil {
		return procdiag.Answer{}, err
	}
	return hostdproto.Diagnostics(ctx, client, process, item)
}
