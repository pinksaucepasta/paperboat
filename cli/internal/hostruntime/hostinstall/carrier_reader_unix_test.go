//go:build darwin || linux

package hostinstall

import "testing"

// The carrier descriptor is for root and the operator account only: another member of the operator's group can open
// the 0640 file but is refused its contents.
func TestOnlyRootAndTheOperatorReadTheCarrierDescriptor(t *testing.T) {
	c := CarrierConfig{UID: 1001, GID: 1001}
	for euid, allowed := range map[int]bool{0: true, 1001: true, 1002: false, -1: false} {
		if got := carrierReaderAllowed(euid, c); got != allowed {
			t.Errorf("euid %d allowed=%v, want %v", euid, got, allowed)
		}
	}
}
