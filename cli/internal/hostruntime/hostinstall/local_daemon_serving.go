package hostinstall

import "github.com/pinksaucepasta/paperboat/cli/internal/localapi"

// localDaemonServing says the local daemon of this install is up: ready, or signed out (the account revoked this
// computer's sign-in) on a machine whose registration is on disk. An install replaces code and cannot sign anyone
// in, so a signed-out daemon must not fail the install and roll it back (a Windows test VM, 2026-11-12: install_readiness
// failed on "awaiting_enrollment" every time). A daemon without a registration is awaiting enrollment for real.
func localDaemonServing(state localapi.Snapshot, version string, registered bool) bool {
	if state.DaemonVersion != version {
		return false
	}
	if state.DaemonState == "ready" {
		return true
	}
	// An install needs no server: a daemon whose only problem is an unreachable server serves and reconnects
	// later (S11, 2026-12-05: offline upgrades hung and rolled back).
	if state.DaemonState == "degraded" && len(state.Health) == 1 && state.Health[0].Code == "control_plane_unavailable" {
		return true
	}
	if state.DaemonState != "awaiting_enrollment" || !registered {
		return false
	}
	for _, item := range state.Health {
		if item.Code == "authentication_required" {
			return true
		}
	}
	return false
}
