package selfhost

import (
	"net/netip"
	"testing"
)

// A node an admin added may have a private address; a workspace's own only with the staging switch. Loopback, link-local, cloud
// metadata and documentation ranges stay refused either way.
func TestPrivateIngressIsAcceptedOnlyWhenAllowed(t *testing.T) {
	var service Service
	private := []string{"192.168.31.149", "10.0.0.7", "172.16.4.2", "fd00::1", "100.64.0.9"}
	never := []string{"127.0.0.1", "169.254.1.1", "::1", "192.0.2.1", "0.0.0.1", "169.254.169.254", "100.100.100.200"}
	for _, text := range private {
		for _, scope := range []string{"account", "team", ""} {
			if service.ingressIP(netip.MustParseAddr(text), scope) {
				t.Fatalf("%s accepted for scope %q", text, scope)
			}
		}
		if !service.ingressIP(netip.MustParseAddr(text), "global") {
			t.Fatalf("%s refused for a node an admin added", text)
		}
	}
	for _, text := range never {
		if service.ingressIP(netip.MustParseAddr(text), "global") {
			t.Fatalf("%s accepted for a node an admin added", text)
		}
	}
	service.AllowPrivateIngress()
	for _, text := range private {
		if !service.ingressIP(netip.MustParseAddr(text), "account") || !service.validHost(text, "account") {
			t.Fatalf("%s refused with the staging switch", text)
		}
	}
	for _, text := range never {
		if service.ingressIP(netip.MustParseAddr(text), "account") {
			t.Fatalf("%s accepted with the staging switch", text)
		}
	}
}
