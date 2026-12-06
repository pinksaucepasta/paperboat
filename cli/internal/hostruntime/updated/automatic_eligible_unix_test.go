//go:build darwin || linux

package updated

import "testing"

// The automatic updater acts only on a running, enabled, signed-in machine (user decision 2026-12-07): a stopped (S2,
// S5), signed-out, revoked or never-paired (S3, S4, S6: awaiting enrollment) or service-disabled (S10) machine is left.
func TestAutomaticUpdateEligibleOnlyForARunningSignedInMachine(t *testing.T) {
	ready := UnixParticipantProbe{Running: true, Enabled: true, State: "ready"}
	for name, probe := range map[string]UnixParticipantProbe{
		"ready":                       ready,
		"degraded (repair by update)": {Running: true, Enabled: true, State: "degraded"},
		"offline from the server":     {Running: true, Enabled: true, State: "degraded", ControlPlaneUnavailableOnly: true},
	} {
		if !automaticUpdateEligible(probe) {
			t.Errorf("%s: not eligible", name)
		}
	}
	stopped, disabled, signedOut := ready, ready, ready
	stopped.Running, disabled.Enabled, signedOut.State = false, false, "awaiting_enrollment"
	for name, probe := range map[string]UnixParticipantProbe{"stopped": stopped, "service disabled": disabled, "signed out or revoked": signedOut} {
		if automaticUpdateEligible(probe) {
			t.Errorf("%s: eligible", name)
		}
	}
}
