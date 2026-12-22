package runtimeport

import (
	"net"
	"strconv"
	"testing"
)

// A host serves any number of OS users: each account starts at its own port and probes forward, so no count of users
// exhausts a fixed pair (the third Windows user of one host could not install with 38080 and 48080).
func TestCandidatesStartAtAPortOfTheAccountsOwn(t *testing.T) {
	firstPorts := map[string]bool{}
	for _, seed := range []string{"S-1-5-21-1-1001", "S-1-5-21-1-1002", "S-1-5-21-1-1003", "1000", "1001", "1002"} {
		candidates := Candidates(seed)
		if len(candidates) != Attempts || candidates[0] != Candidates(seed)[0] {
			t.Fatalf("%s: %d candidates, first not stable", seed, len(candidates))
		}
		for _, address := range candidates {
			_, port, err := net.SplitHostPort(address)
			number, convErr := strconv.Atoi(port)
			if err != nil || convErr != nil || !IsCandidate(seed, uint16(number)) {
				t.Fatalf("%s: candidate %q is outside the runtime port range", seed, address)
			}
		}
		firstPorts[candidates[0]] = true
	}
	if len(firstPorts) < 5 {
		t.Fatalf("users share their first port: %v", firstPorts)
	}
}
