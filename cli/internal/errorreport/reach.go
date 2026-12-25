package errorreport

import "errors"

// ReachCause is why a machine could not be reached, as the local machine page words it. A dial error names it
// through DiagnosticReach (hostruntime/tunnellease, tunnel), so the page never reads error text.
type ReachCause string

const (
	ReachGrantRefused ReachCause = "grant_refused"  // the server refused the access grant
	ReachNotInNetwork ReachCause = "not_in_network" // the machine is not in this device's private network
	ReachNoPath       ReachCause = "no_path"        // neither a direct nor a relay path
	ReachTimeout      ReachCause = "timeout"        // the connection did not complete in time
)

// MachineReach reads a failed machine dial. reached is true when the dial got to the service on the machine
// (stage target_connect), so only that service failed; otherwise cause is the typed reason, or empty when the
// dial names none.
func MachineReach(err error) (reached bool, cause ReachCause) {
	var staged interface{ DiagnosticStage() string }
	if errors.As(err, &staged) && staged.DiagnosticStage() == "target_connect" {
		return true, ""
	}
	var reach interface{ DiagnosticReach() string }
	if errors.As(err, &reach) {
		return false, ReachCause(reach.DiagnosticReach())
	}
	return false, ""
}
