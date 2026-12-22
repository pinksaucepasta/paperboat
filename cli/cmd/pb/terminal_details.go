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
	if len(sessions) == 0 {
		return nil
	}
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return nil
	}
	local, err := localapi.NewClient(paths.SocketPath, time.Duration(config.PeerConnectTimeoutMilliseconds)*time.Millisecond)
	if err != nil {
		return nil
	}
	grants, err := client.TerminalDetailGrants(ctx, sessions)
	if err != nil {
		return nil
	}
	return tunnel.ReadTerminalDetails(ctx, tunnel.LocalPeerTunnel{Client: local}, grants)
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
		if session.State != "closed" && session.Target.Status == "ready" {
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
