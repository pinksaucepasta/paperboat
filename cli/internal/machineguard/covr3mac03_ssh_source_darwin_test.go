//go:build darwin

package machineguard

import (
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// TestCovR3Mac03SSHSourceAddress pins journal acceptance of managed SSH
// source addresses: exactly the LoopbackSources pool (127.0.<0-63>.200) is
// accepted, neighbours outside the pool are refused.
//
// Mutation: replacing the pool membership test at protection_darwin.go:297
// with a last-octet-only check accepts 127.0.64.200 and 127.100.0.200-style
// addresses this test demands refused.
func TestCovR3Mac03SSHSourceAddress(t *testing.T) {
	for _, covR3mac03Source := range wire.LoopbackSources() {
		if !sshSourceAddress(covR3mac03Source.String()) {
			t.Errorf("pool source %s refused", covR3mac03Source)
		}
	}
	for _, covR3mac03Address := range []string{
		"127.0.64.200", // slot just past the 64-address pool
		"127.0.0.201",  // last octet past the source octet
		"127.0.0.199",
		"127.100.0.4", // owned machine range, not an SSH source
		"127.100.0.1", // browser gateway
		"127.0.0.1",   // canonical loopback
		"::1",
		"",
		"garbage",
		"127.0.0.200 ",
	} {
		if sshSourceAddress(covR3mac03Address) {
			t.Errorf("non-source address %q accepted as SSH source", covR3mac03Address)
		}
	}
}
