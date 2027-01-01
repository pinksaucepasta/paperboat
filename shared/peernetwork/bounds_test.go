package peernetwork

import "testing"

// The byte bound of a signed configuration must carry MaxEndpoints peers (~1.3 KiB each), or a large
// account gets 409 peer_network_too_large and new carriers exit.
func TestConfigurationBytesCarryEveryEndpoint(t *testing.T) {
	const measuredPeerWithTwoScopes = 1298
	if MaxPeerBytes < measuredPeerWithTwoScopes || MaxConfigurationBytes < MaxEndpoints*MaxPeerBytes {
		t.Fatalf("MaxConfigurationBytes=%d cannot carry %d peers of %d bytes", MaxConfigurationBytes, MaxEndpoints, MaxPeerBytes)
	}
}
