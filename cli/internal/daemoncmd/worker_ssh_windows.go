//go:build windows

package daemoncmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// runLocalDaemon starts the user daemon; the host child's hooks give it the worker's SSH and file transfer counts.
func runLocalDaemon(ctx context.Context, hooks localDaemonHooks, config localdaemon.DaemonConfig) error {
	procdiag.EnableSampling()
	config.PeerDiagnostics = peerDiagnostics
	hooks.apply(&config)
	return localdaemon.Run(ctx, config)
}

// peerDiagnostics asks hostd inside this host child for its own or its worker's diagnostics, over its private pipe
// with the in-memory token.
func peerDiagnostics(ctx context.Context, process, item string) (procdiag.Answer, error) {
	socket, token, err := currentHostChildHostd()
	if err != nil {
		return procdiag.Answer{}, err
	}
	sid, err := hostdOwnerSID()
	if err != nil {
		return procdiag.Answer{}, err
	}
	client, err := hostdproto.NewClient(socket, token, peerDiagnosticsTimeout, sid)
	if err != nil {
		return procdiag.Answer{}, err
	}
	return hostdproto.Diagnostics(ctx, client, process, item)
}
