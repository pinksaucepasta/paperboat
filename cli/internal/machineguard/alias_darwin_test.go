//go:build darwin

package machineguard

import "testing"

// TestDarwinAliasExistsProbesLoopback pins the unprivileged probe: the always-present loopback address
// reports configured, a never-aliased machine-range address reports absent with no error (EADDRNOTAVAIL is an expected
// outcome, not a failure).
func TestDarwinAliasExistsProbesLoopback(t *testing.T) {
	testCases := []struct {
		testAddress string
		testWant    bool
	}{
		{testAddress: "127.0.0.1", testWant: true},
		{testAddress: "127.100.253.68", testWant: false},
	}
	for _, testCase := range testCases {
		testGot, testErr := darwinAliasExists(testCase.testAddress)
		if testErr != nil {
			t.Fatalf("probe %s: %v", testCase.testAddress, testErr)
		}
		if testGot != testCase.testWant {
			t.Fatalf("probe %s = %v, want %v", testCase.testAddress, testGot, testCase.testWant)
		}
	}
}
