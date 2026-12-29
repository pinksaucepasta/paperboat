package httpapi

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// writePlanLimitReached answers a new resource refused past its plan's count limit with the
// typed code (machine_limit_reached, tunnel_limit_reached, browser_terminal_limit_reached, raw_tunnels_limit_reached, tunnel_names_limit_reached),
// the limit, the plan and the console Billing page to upgrade from.
func writePlanLimitReached(w http.ResponseWriter, r *http.Request, err error) bool {
	var limit *planlimits.LimitError
	if !errors.As(err, &limit) {
		return false
	}
	writeErrorDetails(w, r, http.StatusConflict, limit.Code(), planLimitMessage(limit), planLimitDetails(limit))
	return true
}

// planLimitDetails are the limit, the plan and the Billing page pb reads to word the refusal itself (cli api errors).
func planLimitDetails(limit *planlimits.LimitError) map[string]any {
	details := map[string]any{"kind": string(limit.Kind), "plan": string(limit.Plan), "limit": limit.Limit, "used": limit.Used}
	if limit.BillingURL != "" {
		details["billing_url"] = limit.BillingURL
	}
	return details
}

// RawTunnelsNeedPro answers a public TCP or UDP tunnel on a plan that includes none (Free).
const RawTunnelsNeedPro = "Public TCP and UDP tunnels need Pro or your own edge (add one under Network, Regions). Private access works already, with nothing to create."

// BrowserPublicNeedsPro answers a fully public viewer policy on the Free plan (P4); a self-hosted edge is not gated.
const BrowserPublicNeedsPro = "On the Free plan, only you and people you add can open a link. Upgrade to Pro to make it public, or add your own edge under Network, Regions."

func planLimitMessage(l *planlimits.LimitError) string {
	if l.Plan == planlimits.None { // a server without billing: only its safety ceiling refuses
		if l.Kind == planlimits.Publications {
			return fmt.Sprintf("This server allows %d active tunnels in one workspace; each extra name on our domain counts as one. Remove one you no longer use.", l.Limit)
		}
		noun := map[planlimits.Kind]string{planlimits.Machines: "machines", planlimits.RawTunnels: "TCP and UDP tunnels"}[l.Kind]
		return fmt.Sprintf("This server allows %d %s in one workspace. Remove one you no longer use.", l.Limit, cmp.Or(noun, "open browser terminals"))
	}
	switch l.Kind {
	case planlimits.Machines:
		return fmt.Sprintf("This workspace has reached its plan's limit of %d machines. Remove machines you no longer use, or upgrade your plan.", l.Limit)
	case planlimits.Publications:
		return fmt.Sprintf("This workspace has reached its plan's limit of %d active tunnels; each extra name on our domain counts as one. Pause or stop one you no longer need, or upgrade your plan.", l.Limit)
	case planlimits.Names:
		return fmt.Sprintf("You have %d names reserved. Remove a tunnel or an extra name to add another.", l.Used)
	case planlimits.RawTunnels:
		if l.Limit == 0 && l.Plan == planlimits.Free {
			return RawTunnelsNeedPro
		}
		return fmt.Sprintf("This workspace has reached its plan's limit of %d TCP and UDP tunnels. Stop one you no longer need, upgrade your plan, or run your own tunnel edge (self-hosted tunnels are not limited).", l.Limit)
	default:
		return fmt.Sprintf("This workspace has reached its plan's limit of %d open browser terminals. Close one, or upgrade your plan.", l.Limit)
	}
}

// writeTunnelLimitReached answers a new tunnel past the plan's active limit in
// the tunnel error schema: nothing was created, upgrading or stopping one is the way out.
func writeTunnelLimitReached(w http.ResponseWriter, r *http.Request, err error) bool {
	var teamLimit *teams.LimitError
	if errors.As(err, &teamLimit) {
		writeTunnelAPIError(w, r, http.StatusConflict, "team_limit", fmt.Sprintf("Team limit reached: %d of %d %s. Remove one you no longer need and retry. No resource was created.", teamLimit.Used, teamLimit.Limit, teamLimit.Noun()), "unchanged", false, "remove_unused_entries")
		return true
	}
	var limit *planlimits.LimitError
	if !errors.As(err, &limit) {
		return false
	}
	// The details let pb word the refusal (R7 b: without them a Free TCP tunnel read as the generic limit text).
	action := "upgrade_plan"
	if limit.Plan == planlimits.None {
		action = "remove_unused_entries"
	}
	writeTunnelErrorDetails(w, r, http.StatusConflict, limit.Code(), planLimitMessage(limit)+" Nothing was changed.", "unchanged", false, action, planLimitDetails(limit))
	return true
}
