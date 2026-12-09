package tailnet

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
)

// The relay's WSS client gets a tunnel only from a signed tunnel URL of a pinned relay.
func TestRelayTunnelOnlyForAPinnedRelayWithATunnelURL(t *testing.T) {
	tunnel, err := carriertunnel.URL("eu-a.runtime.example.test", carriertunnel.TargetRelay)
	if err != nil {
		t.Fatal(err)
	}
	pin := "q83vq83vq83vq83vq83vq83vq83vq83vq83vq83vq80"
	if relayTunnel(RegionalNode{TunnelURL: tunnel, TLSSPKISHA256: pin}) == nil {
		t.Fatal("a pinned relay with a tunnel URL got no tunnel")
	}
	if relayTunnel(RegionalNode{TLSSPKISHA256: pin}) != nil {
		t.Fatal("an empty tunnel URL got a tunnel")
	}
	if relayTunnel(RegionalNode{TunnelURL: tunnel}) != nil {
		t.Fatal("an unpinned relay got a tunnel: its inner TLS would trust the system roots")
	}
}
