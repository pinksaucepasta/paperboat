package devicetype

import "testing"

func TestValid(t *testing.T) {
	for _, s := range All {
		if !Valid(s) {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []string{"", "Laptop", "tablet", "laptop "} {
		if Valid(s) {
			t.Errorf("%q should not be valid", s)
		}
	}
}
