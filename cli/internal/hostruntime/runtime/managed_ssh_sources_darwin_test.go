//go:build darwin

package runtime

import "testing"

// Without a keeper the bridge would trust that every 127/8 address routes, which macOS does not do.
func TestManagedSSHAsksTheGuardForSourcesOnMacOS(t *testing.T) {
	if managedSSHSources() == nil {
		t.Fatal("macOS has no managed SSH source keeper")
	}
}
