package exitnode

import "fmt"

// State is whether the selected exit node carries traffic now.
type State string

const (
	// Off: no exit node is selected.
	Off State = "off"
	// Active: the PAC sends browsers and proxy-aware apps through the exit node.
	Active State = "active"
	// Offline: selected but its machine is offline, so nothing is routed to it.
	Offline State = "offline"
	// NotAllowed: selected but no longer offered to this user (exit_node policy or offer withdrawn).
	NotAllowed State = "not_allowed"
)

// scopeLine is the honest scope of an exit node, printed whenever one is active (CONTRACT.md §0).
const scopeLine = "Browsers and proxy-aware apps go through %s. Other apps use your network. Not a kill switch."

// Status is the selection evaluated against what the server says now.
type Status struct {
	State     State  `json:"state"`
	MachineID string `json:"machine_id,omitempty"`
	Machine   string `json:"machine,omitempty"`
	Line      string `json:"message"`
}

// Evaluate decides the state of a selection: allowed is the viewer snapshot's exit_node for the machine
// (offered and permitted), online whether the machine is connected. Only Active routes anything.
func Evaluate(selection Selection, selected, allowed, online bool) Status {
	status := Status{State: Off, Line: "No exit node. All apps use your network."}
	if !selected {
		return status
	}
	status.MachineID, status.Machine = selection.MachineID, selection.Alias
	switch {
	case !allowed:
		status.State = NotAllowed
		status.Line = selection.Alias + " is no longer an exit node you may use, so nothing goes through it: all apps use your network. Its managers offer it with `pb exit offer`, and the policy action exit_node decides who may use it. Run `pb exit off` to stop using it."
	case !online:
		status.State = Offline
		status.Line = selection.Alias + " is offline, so nothing goes through it: all apps use your network until it is back. Run `pb exit off` to stop using it."
	default:
		status.State = Active
		status.Line = fmt.Sprintf(scopeLine, selection.Alias)
	}
	return status
}
