//go:build windows

package daemoncmd

import (
	"context"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// runLocalDaemon starts the user daemon. On Windows the managed SSH sessions are bridged by the hostd worker, a
// separate process: the daemon asks its hostd for that count so /v1/connections (and the update guards reading it)
// includes them, as the Unix updater service does.
func runLocalDaemon(ctx context.Context, config localdaemon.DaemonConfig) error {
	procdiag.EnableSampling()
	config.WorkerOpenSSH = workerOpenSSH
	config.PeerDiagnostics = peerDiagnostics
	return localdaemon.Run(ctx, config)
}

func workerOpenSSH(ctx context.Context) (int, error) {
	client, err := installedHostdClient(localapi.WorkerOpenSSHTimeout)
	if err != nil {
		return 0, err
	}
	return client.OpenSSH(ctx)
}

// peerDiagnostics asks the installed hostd for its own or its worker's diagnostics.
func peerDiagnostics(ctx context.Context, process, item string) (procdiag.Answer, error) {
	client, err := installedHostdClient(peerDiagnosticsTimeout)
	if err != nil {
		return procdiag.Answer{}, err
	}
	return hostdproto.Diagnostics(ctx, client, process, item)
}

func installedHostdClient(timeout time.Duration) (*hostdproto.Client, error) {
	sid, err := localdaemon.CurrentUserSID()
	if err != nil {
		return nil, err
	}
	installed, err := hostinstall.LoadWindowsRuntimeConfig()
	if err != nil {
		return nil, err
	}
	token, err := os.ReadFile(hostinstall.WindowsHostdTokenPath())
	if err != nil {
		return nil, err
	}
	defer clear(token)
	return hostdproto.NewClient(installed.HostdSocket, token, timeout, sid)
}
