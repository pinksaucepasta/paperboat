//go:build darwin

package runtime

import "testing"

// Without the guard every account would reach sshd from 127.0.0.1.
func TestManagedSSHAsksTheGuardForSourcesOnMacOS(t *testing.T) {
	if managedSSHSources() == nil {
		t.Fatal("macOS has no managed SSH source guard")
	}
}
