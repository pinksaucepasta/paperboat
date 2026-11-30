//go:build linux

package machineguard

import (
	"strings"
	"testing"
)

// A guard that keeps failing is restarted with a growing delay, never in a tight loop (rehearsal 2026-11-30: every
// restart of a refused machine sent a renewal at once). The first restart stays fast: DNS is protected again quickly.
func TestGuardUnitRestartDelayGrows(t *testing.T) {
	unit := Units()["paperboat-machineguard.service"]
	for _, want := range []string{"Restart=on-failure", "RestartSec=1", "RestartSteps=5", "RestartMaxDelaySec=30s"} {
		if !strings.Contains(unit, want+"\n") {
			t.Fatalf("guard unit lacks %q:\n%s", want, unit)
		}
	}
}
