//go:build !windows

package daemoncmd

import (
	"context"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// runLocalDaemon starts the user daemon. The Unix updater service asks the worker for its SSH count itself.
func runLocalDaemon(ctx context.Context, hooks localDaemonHooks, config localdaemon.DaemonConfig) error {
	procdiag.EnableSampling()
	config.PeerDiagnostics = hostdDiagnostics(runtime.GOOS, config.OwnerUID)
	hooks.apply(&config)
	return localdaemon.Run(ctx, config)
}

// hostdDiagnostics asks hostd inside this host child over its private socket with the in-memory token.
func hostdDiagnostics(string, int) procdiag.Peer {
	return func(ctx context.Context, process, item string) (procdiag.Answer, error) {
		socket, token, err := currentHostChildHostd()
		if err != nil {
			return procdiag.Answer{}, err
		}
		client, err := hostdproto.NewClient(socket, token, peerDiagnosticsTimeout, "")
		if err != nil {
			return procdiag.Answer{}, err
		}
		return hostdproto.Diagnostics(ctx, client, process, item)
	}
}
