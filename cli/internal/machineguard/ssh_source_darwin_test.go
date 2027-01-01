//go:build darwin

package machineguard

import (
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// TestSSHSourceAddress pins which addresses managed SSH may ask for: exactly the LoopbackSources pool
// (127.0.<0-63>.200) is accepted, neighbours outside the pool are refused.
func TestSSHSourceAddress(t *testing.T) {
	for _, testSource := range wire.LoopbackSources() {
		if !sshSourceAddress(testSource.String()) {
			t.Errorf("pool source %s refused", testSource)
		}
	}
	for _, testAddress := range []string{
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
		if sshSourceAddress(testAddress) {
			t.Errorf("non-source address %q accepted as SSH source", testAddress)
		}
	}
}
