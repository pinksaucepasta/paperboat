package config

import "testing"

// Public TCP tunnels need Pro (user decision 2026-11-28): Free defaults to 0 and 0 is valid; Pro must allow at least one.
func TestPublicPortLimitsFreeIsZero(t *testing.T) {
	c := Default()
	for _, got := range []PublicPortLimit{c.Billing.Limits.PublicTCP, c.Billing.Limits.PublicUDP} {
		if got.Free != 0 || got.Pro != 10 || got.TeamPerSeat != 10 {
			t.Fatalf("default public TCP and UDP limits %+v, want Free 0, Pro 10, Team 10 per seat", got)
		}
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Free 0 refused: %v", err)
	}
	for name, mutate := range map[string]func(*PublicPortLimit){
		"negative free":  func(l *PublicPortLimit) { l.Free = -1 },
		"zero pro":       func(l *PublicPortLimit) { l.Pro = 0 },
		"pro below free": func(l *PublicPortLimit) { l.Free, l.Pro = 5, 2 },
		"zero team":      func(l *PublicPortLimit) { l.TeamPerSeat = 0 },
	} {
		bad := Default()
		mutate(&bad.Billing.Limits.PublicTCP)
		if bad.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
		bad = Default()
		mutate(&bad.Billing.Limits.PublicUDP)
		if bad.Validate() == nil {
			t.Fatalf("%s accepted for UDP", name)
		}
	}
}
