package runtime

import (
	"context"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// workerRelayWatcher measures this machine's relays about every minute, homes the listener by them and reports
// them as the machine, so a machine with no person signed in has its times too. A running daemon measures: its round is taken over.
func workerRelayWatcher(authority *tailnet.Authority, api *clientapi.Client, machineID string) *netlatency.Watcher {
	report := &netlatency.Reporter{
		Report: func(ctx context.Context, measurements []netlatency.Measurement) error {
			relays := make([]clientapi.RelayLatency, len(measurements)) // empty, not null: "no relay answers"
			for i, m := range measurements {
				relays[i] = clientapi.RelayLatency{NodeID: m.NodeID, RTTMillis: m.RTTMillis}
			}
			operation, err := uuid.NewRandom()
			if err != nil {
				return err
			}
			return api.ReportOwnRelayLatency(ctx, "operation_"+operation.String(), relays)
		},
		OnFailure: func(stage string, err error, lasting bool) {
			observe := errorreport.Current().ObserveFailure
			if lasting {
				observe = errorreport.Current().CaptureLasting
			}
			observe(context.Background(), "paperboat-daemon", "relay_latency", "relay_"+stage, "relay_latency_failed", err)
		},
	}
	return &netlatency.Watcher{
		Wake: authority.RelayProbeWake,
		Targets: func(context.Context) ([]netlatency.Target, error) {
			nodes, err := authority.RegionalNodes(time.Now().UTC())
			return relayTargets(nodes), err
		},
		Measure: func(ctx context.Context, targets []netlatency.Target) []netlatency.Measurement {
			return relayTimes(ctx, targets, measureByDaemon, nil)
		},
		Observe: func(ctx context.Context, at time.Time, woke bool, probed []string, measurements []netlatency.Measurement) {
			rtts := make(map[string]time.Duration, len(measurements))
			for _, m := range measurements {
				rtts[m.NodeID] = time.Duration(m.RTTMillis) * time.Millisecond
			}
			authority.SteerHome(ctx, at, probed, rtts) // the times order the allowed relays: peers find this machine on the nearest
			report.Observe(ctx, at, woke, measurements)
		},
	}
}

func relayTargets(nodes []tailnet.RegionalNode) []netlatency.Target {
	var targets []netlatency.Target
	for _, node := range nodes {
		if len(targets) < netlatency.MaxTargets && slices.Contains(node.Roles, "relay") && node.NodeID != "" && node.EndpointHost != "" && node.EndpointTCPPort != 0 {
			targets = append(targets, netlatency.Target{NodeID: node.NodeID, Address: net.JoinHostPort(node.DialHost(), strconv.Itoa(int(node.EndpointTCPPort)))})
		}
	}
	return targets
}

// relayTimes asks the daemon, and measures itself when none answers. Only the targets are returned: the server
// refuses a whole report that names a relay the account may not use.
func relayTimes(ctx context.Context, targets []netlatency.Target, daemon func(context.Context, []netlatency.Target) ([]netlatency.Measurement, error), dial netlatency.Dial) []netlatency.Measurement {
	times, err := daemon(ctx, targets)
	if err != nil {
		return netlatency.Measure(ctx, targets, dial)
	}
	return slices.DeleteFunc(times, func(m netlatency.Measurement) bool {
		return !slices.ContainsFunc(targets, func(t netlatency.Target) bool { return t.NodeID == m.NodeID })
	})
}
