package reporting

import "testing"

func TestFaultCarriesSharedFields(t *testing.T) {
	if missing := MissingFaultFields(Fault{}); len(missing) != 0 {
		t.Fatalf("Fault lacks shared fields %v", missing)
	}
}
