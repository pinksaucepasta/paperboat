package main

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// readTerminalDetails asks the machines what these sessions show, through this computer's daemon. Paperboat's servers
// only sign the question. Without an answer (no daemon, a machine away) a list shows the sessions without it.
func readTerminalDetails(ctx context.Context, client *api.Client, sessions []string) map[string]terminaldetails.Session {
	local := localPeerTunnel(ctx)
	if len(sessions) == 0 || local.Client == nil {
		return nil
	}
	grants, err := client.TerminalDetailGrants(ctx, sessions)
	if err != nil {
		return nil
	}
	return tunnel.ReadTerminalDetails(ctx, local, grants)
}

// localPeerTunnel reaches machines through this computer's daemon; it has no Client when there is none to use.
func localPeerTunnel(ctx context.Context) tunnel.LocalPeerTunnel {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return tunnel.LocalPeerTunnel{}
	}
	local, err := localapi.NewClient(paths.SocketPath, time.Duration(config.PeerConnectTimeoutMilliseconds)*time.Millisecond)
	if err != nil {
		return tunnel.LocalPeerTunnel{}
	}
	return tunnel.LocalPeerTunnel{Client: local}
}

// describeSessions adds what the machine says about its open sessions.
func describeSessions(ctx context.Context, client *api.Client, sessions []api.TerminalSession) {
	var open []string
	for _, session := range sessions {
		if session.State != "closed" {
			open = append(open, session.ID)
		}
	}
	details := hostDependenciesOf(ctx).terminalDetails(ctx, client, open)
	for i := range sessions {
		if found, ok := details[sessions[i].ID]; ok {
			sessions[i].Describe(found)
		}
	}
}

// describeSharedSessions is describeSessions for the catalog, whose sessions are on many machines.
func describeSharedSessions(ctx context.Context, client *api.Client, sessions []api.SharedTerminalSession) {
	var open []string
	for _, session := range sessions {
		if session.State != "closed" && session.Target.Status == "ready" && !session.BrowserOnly {
			open = append(open, session.ID)
		}
	}
	details := hostDependenciesOf(ctx).terminalDetails(ctx, client, open)
	for i := range sessions {
		if found, ok := details[sessions[i].ID]; ok {
			sessions[i].Describe(found)
		}
	}
}
