package lanaddr

import (
	"net/netip"
	"testing"
)

func TestHostLabelsRoundTrip(t *testing.T) {
	for _, text := range []string{"192.168.1.50", "10.0.0.1", "fd00::50", "2001:db8::1"} {
		ip := netip.MustParseAddr(text)
		got, rest, ok := CutHostLabels(HostLabels(ip) + ".home.example.test")
		if !ok || got != ip || rest != "home.example.test" {
			t.Errorf("%s: %v %q %v", text, got, rest, ok)
		}
	}
	for _, name := range []string{"nas.home.example.test", "192.168.1.home.example.test", "192.168.1.50", "192.168.1.050.home.test", "192.168.1.300.home.test", "fd00--50.home.example.test", "22.nas.home.example.test", ""} {
		if ip, rest, ok := CutHostLabels(name); ok {
			t.Errorf("%q read as %v + %q", name, ip, rest)
		}
	}
}
