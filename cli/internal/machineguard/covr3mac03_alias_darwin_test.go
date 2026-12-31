//go:build darwin

package machineguard

import "testing"

// TestCovR3Mac03DarwinAliasExistsProbesLoopback pins the unprivileged probe:
// the always-present loopback address reports configured, a never-aliased
// machine-range address reports absent with no error (EADDRNOTAVAIL is an
// expected outcome, not a failure).
//
// Mutation: inverting the EADDRNOTAVAIL branch at protection_darwin.go:68-70
// makes the absent address report configured (or error), failing this test.
func TestCovR3Mac03DarwinAliasExistsProbesLoopback(t *testing.T) {
	covR3mac03Cases := []struct {
		covR3mac03Address string
		covR3mac03Want    bool
	}{
		{covR3mac03Address: "127.0.0.1", covR3mac03Want: true},
		{covR3mac03Address: "127.100.253.68", covR3mac03Want: false},
	}
	for _, covR3mac03Case := range covR3mac03Cases {
		covR3mac03Got, covR3mac03Err := darwinAliasExists(covR3mac03Case.covR3mac03Address)
		if covR3mac03Err != nil {
			t.Fatalf("probe %s: %v", covR3mac03Case.covR3mac03Address, covR3mac03Err)
		}
		if covR3mac03Got != covR3mac03Case.covR3mac03Want {
			t.Fatalf("probe %s = %v, want %v", covR3mac03Case.covR3mac03Address, covR3mac03Got, covR3mac03Case.covR3mac03Want)
		}
	}
}
