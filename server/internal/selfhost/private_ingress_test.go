package selfhost

import (
	"net/netip"
	"testing"
)

// Staging on a LAN (Linux test VM) claims a node at a private address only when the service allows it;
// loopback, link-local and documentation ranges stay refused either way.
func TestPrivateIngressIsAcceptedOnlyWhenAllowed(t *testing.T) {
	var service Service
	private := []string{"192.168.31.149", "10.0.0.7", "172.16.4.2", "fd00::1", "100.64.0.9"}
	never := []string{"127.0.0.1", "169.254.1.1", "::1", "192.0.2.1", "0.0.0.1", "fd00:ec2::254", "fd00:c1::a9fe:a9fe", "168.63.129.16", "100.100.100.200"}
	for _, text := range private {
		if service.ingressIP(netip.MustParseAddr(text)) {
			t.Fatalf("%s accepted without the staging switch", text)
		}
	}
	service.AllowPrivateIngress()
	for _, text := range private {
		if !service.ingressIP(netip.MustParseAddr(text)) || !validHost(text, service.ingressIP) {
			t.Fatalf("%s refused with the staging switch", text)
		}
	}
	for _, text := range never {
		if service.ingressIP(netip.MustParseAddr(text)) {
			t.Fatalf("%s accepted with the staging switch", text)
		}
	}
}

// Without the switch a private address is only for a machine an admin adds for everybody.
func TestAPrivateAddressIsForAnAdminsMachine(t *testing.T) {
	var service Service
	for kind, want := range map[string]bool{"global": true, "account": false, "team": false, "": false} {
		if _, _, err := claimTarget(t.Context(), "10.0.0.7:7277", service.ingressFor(kind)); (err == nil) != want {
			t.Errorf("%q: %v", kind, err)
		}
		if validHost("10.0.0.7", service.ingressFor(kind)) != want {
			t.Errorf("%q: as the node's own address", kind)
		}
	}
	for _, never := range []string{"127.0.0.1", "169.254.169.254", "::1", "0.0.0.0", "::ffff:169.254.169.254", "fd00:ec2::254", "fd20:ce::254", "100.100.100.200"} {
		if _, _, err := claimTarget(t.Context(), never, service.ingressFor("global")); err == nil {
			t.Errorf("%s was accepted", never)
		}
	}
}
