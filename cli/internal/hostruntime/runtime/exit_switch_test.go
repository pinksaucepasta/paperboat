//go:build linux || darwin || windows

package runtime

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

// A failed lookup falls back to the addresses the host had.
func TestAddressesOfAHostThatStaysDirect(t *testing.T) {
	address := netip.MustParseAddr("203.0.113.20")
	var failing error
	old := lookupDirect
	lookupDirect = func(context.Context, string, string) ([]netip.Addr, error) {
		if failing != nil {
			return nil, failing
		}
		return []netip.Addr{address}, nil
	}
	t.Cleanup(func() { lookupDirect = old })
	for range 2 {
		if got := addressesOf(t.Context(), "api.example.test"); len(got) != 1 || got[0] != address {
			t.Fatalf("addresses %v with %v", got, failing)
		}
		failing = errors.New("no name server")
	}
	if got := addressesOf(t.Context(), "unknown.example.test"); got != nil {
		t.Fatalf("addresses of an unknown host: %v", got)
	}
}
