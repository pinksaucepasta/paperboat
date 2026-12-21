package usermachines

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/devicetype"
)

// A reported device type is kept only when it is in the shared list: an id from a newer daemon, a blank or a
// stray space-padded id is stored as unset, never refused.
func TestDetectedDeviceTypeKeepsOnlyListedIDs(t *testing.T) {
	for _, id := range devicetype.All {
		if got := detectedDeviceType(id); !got.Valid || got.String != id {
			t.Errorf("detectedDeviceType(%q) = %+v, want it kept", id, got)
		}
	}
	if got := detectedDeviceType("  mac-mini "); !got.Valid || got.String != devicetype.MacMini {
		t.Errorf("padded id = %+v, want mac-mini", got)
	}
	for _, reported := range []string{"", "  ", "quantum-toaster", "Laptop"} {
		if got := detectedDeviceType(reported); got.Valid || got.String != "" {
			t.Errorf("detectedDeviceType(%q) = %+v, want unset", reported, got)
		}
	}
}
