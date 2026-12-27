package machineservices

import (
	"net/netip"
	"testing"
	"time"
)

// A published device follows its card to another address only when that says one thing: one private IPv4 address.
func TestMovedTo(t *testing.T) {
	const mac = "3c:5a:b4:12:9f:01"
	at := func(mac string, ips ...string) (out []Neighbor) {
		for _, ip := range ips {
			out = append(out, Neighbor{IP: ip, MAC: mac})
		}
		return out
	}
	if to, ok := MovedTo(mac, "192.168.1.20", at(mac, "192.168.1.31")); !ok || to != netip.MustParseAddr("192.168.1.31") {
		t.Fatalf("a moved device: %v %v", to, ok)
	}
	for name, c := range map[string]struct {
		mac  string
		seen []Neighbor
	}{
		"still there":                   {mac, at(mac, "192.168.1.20")},
		"the old address still answers": {mac, at(mac, "192.168.1.20", "192.168.1.31")},
		"a router answering for many":   {mac, at(mac, "192.168.1.31", "192.168.1.32")},
		"not seen":                      {mac, at("3c:5a:b4:12:9f:02", "192.168.1.31")},
		"a randomised card":             {"3e:5a:b4:12:9f:01", at("3e:5a:b4:12:9f:01", "192.168.1.31")},
		"no card known":                 {"", at("", "192.168.1.31")},
		"a public address":              {mac, at(mac, "8.8.8.8")},
		"a link-local address":          {mac, at(mac, "169.254.1.5")},
		"only an IPv6 address":          {mac, at(mac, "fd00::31")},
	} {
		if to, ok := MovedTo(c.mac, "192.168.1.20", c.seen); ok {
			t.Errorf("%s: moved to %v", name, to)
		}
	}
	if _, ok := MovedTo(mac, "nas.example.test", at(mac, "192.168.1.31")); ok {
		t.Error("a name target moved")
	}
}

func TestASightingIsCheckedAsADiscoveryIs(t *testing.T) {
	good := Neighbor{IP: "192.168.1.20", MAC: "3C:5A:B4:12:9F:01", Sources: []string{"arp"}, LastSeen: time.Now()}
	out, err := ValidateDiscoveryReport(DiscoveryReport{Seen: &Sighting{Items: []Neighbor{good}, Follow: true}})
	if err != nil || !out.Seen.Follow || out.Seen.Items[0].MAC != "3c:5a:b4:12:9f:01" {
		t.Fatalf("%+v %v", out.Seen, err)
	}
	for name, report := range map[string]DiscoveryReport{
		"with a scan's answer": {Seen: &Sighting{}, RequestedAt: time.Now()},
		"with items beside it": {Seen: &Sighting{}, Items: []Neighbor{good}},
		"a broken item":        {Seen: &Sighting{Items: []Neighbor{{IP: "nas"}}}},
	} {
		if _, err := ValidateDiscoveryReport(report); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
