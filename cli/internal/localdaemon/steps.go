package localdaemon

import (
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// Steps the daemon runs at start or in the background that report into the daemon's step tracker
// (DaemonConfig.Steps). Each is retried with backoff until it succeeds; while one is failing, the snapshot
// names it so pb status and pb doctor show it. Prior art: tailscale's health.Tracker Warnables
// (health/health.go), which tailscale status prints (cmd/tailscale/cli/status.go).
const (
	StepRegisterNetwork = "register_network"
	StepPeerAuthority   = "peer_authority"
	StepMachineServices = "machine_services"
	StepRecipe          = "recipe"
)

var stepTitles = map[string]string{
	StepRegisterNetwork: "This computer isn't registered with the network yet",
	StepPeerAuthority:   "The network configuration isn't verified yet",
	StepMachineServices: "Services on your machines may be out of date",
	StepRecipe:          "This machine's recipe isn't applied yet",
}

const stepRecovery = "Paperboat retries this on its own. If it keeps failing, check this computer's network and that the Paperboat server is reachable."

// stepRootCauses are the health items every step depends on: while one is shown, a step failing because of it
// is not shown again (tailscale Warnable.DependsOn). It also keeps control_plane_unavailable the only item
// during a server outage, which the updater's gate relies on (UpdateProbe.ControlPlaneUnavailableOnly).
var stepRootCauses = []string{"control_plane_unavailable", maintenance.Code, NetworkDownCode, "authentication_required"}

// applySteps adds one error health item per failing step, named and with its cause. A healthy daemon adds none.
func applySteps(snapshot *localapi.Snapshot, steps *health.Registry) {
	if steps == nil {
		return
	}
	for _, item := range snapshot.Health {
		if slices.Contains(stepRootCauses, item.Code) {
			return
		}
	}
	capabilities := steps.Snapshot().Capabilities
	names := make([]string, 0, len(capabilities))
	for name, state := range capabilities {
		if state.State != health.Ready {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		state := capabilities[name]
		title := stepTitles[name]
		if title == "" {
			title = "Daemon step " + name + " failed"
		}
		// The title is one short line (the menu bar app shows it); the cause and the next try are in the recovery.
		cause := "Cause: " + state.Reason
		if state.RetryAfterMs > 0 {
			cause += "; retrying in " + (time.Duration(state.RetryAfterMs) * time.Millisecond).Round(time.Second).String()
		}
		if len(cause) > 256 {
			cause = strings.ToValidUTF8(cause[:253], "") + "..."
		}
		snapshot.Health = append(snapshot.Health, localapi.HealthItem{Code: name, ETag: name, Severity: "error", Title: title, Recovery: cause + ". " + stepRecovery})
	}
}
