package main

import (
	"net/netip"
	"testing"
)

// loopbackBindable must reflect a real listen: a local loopback address
// binds, an unassigned address does not. The fake-injected sources check
// never exercised the real listener.
func TestCovR2DoctorLoopbackBindableReflectsRealListen(t *testing.T) {
	if !loopbackBindable(netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("127.0.0.1 must be bindable")
	}
	if loopbackBindable(netip.MustParseAddr("203.0.113.1")) {
		t.Fatal("203.0.113.1 (TEST-NET-3, unassigned) must not be bindable")
	}
}
