//go:build linux || darwin || windows

package machineguard

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// validOwnedLoopbackAddress gates which journalled addresses darwinRetire may
// remove as lo0 aliases, so it must accept only guard-range addresses that
// could be owned aliases: inside 127.100.0.0/16 with a non-degenerate last
// octet. Unlike validAddressInCIDR it does not exclude the browser gateway
// address (its caller exempts that separately); that asymmetry is pinned here.
func TestCovGuardNetValidOwnedLoopbackAddress(t *testing.T) {
	for _, address := range []string{
		"127.100.23.45",
		splitdns.BrowserGatewayIP, // 127.100.0.1
		"127.100.255.254",
	} {
		if !validOwnedLoopbackAddress(address) {
			t.Errorf("owned loopback address %q refused", address)
		}
	}
	for _, address := range []string{
		"127.100.23.0",   // last octet 0: the subnet address, never an alias
		"127.100.23.255", // last octet 255: the broadcast address, never an alias
		"127.100.0.0",
		"127.100.255.255",
		"127.0.0.1",            // loopback, but outside the machine range
		"127.101.23.45",        // just outside 127.100.0.0/16
		"192.0.2.1",            // foreign address
		"::1",                  // IPv6 loopback
		"::ffff:127.100.23.45", // IPv4-mapped IPv6 is not an IPv4 alias
		"",
		"garbage",
		"127.100.23.45/32",
		"127.100.23",
		"127.100.023.45", // leading zero: not a canonical address
		" 127.100.23.45",
	} {
		if validOwnedLoopbackAddress(address) {
			t.Errorf("foreign or degenerate address %q accepted as owned", address)
		}
	}
}
