package machineguard

// Cleanup operation identifiers are the finite uninstall diagnostic contract.
const (
	CleanupPrecondition        = "guard_precondition"
	CleanupStateInspect        = "guard_state_inspect"
	CleanupUninstall           = "guard_uninstall"
	CleanupTaskRemove          = "guard_task_remove"
	CleanupProcessStop         = "guard_process_stop"
	CleanupWFPRemove           = "guard_wfp_remove"
	CleanupCertificatesCleanup = "guard_certificates_cleanup"
	CleanupPayloadRemove       = "guard_payload_remove"
	CleanupStateRemove         = "guard_state_remove"
	CleanupPayloadParentRemove = "guard_payload_parent_remove"
	CleanupStateParentRemove   = "guard_state_parent_remove"

	MaxCleanupOperations = 11
)

// ValidCleanupOperation rejects identifiers outside the owning cleanup contract.
func ValidCleanupOperation(operation string) bool {
	switch operation {
	case CleanupPrecondition, CleanupStateInspect, CleanupUninstall, CleanupTaskRemove, CleanupProcessStop, CleanupWFPRemove, CleanupCertificatesCleanup, CleanupPayloadRemove, CleanupStateRemove, CleanupPayloadParentRemove, CleanupStateParentRemove:
		return true
	default:
		return false
	}
}
