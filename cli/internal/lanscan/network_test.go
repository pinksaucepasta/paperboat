package lanscan

import (
	"errors"
	"net"
	"net/netip"
	"reflect"
	"testing"
	"time"
)

func TestWhereIs(t *testing.T) {
	prefixes := func(texts ...string) (out []netip.Prefix) {
		for _, text := range texts {
			out = append(out, netip.MustParsePrefix(text))
		}
		return out
	}
	wifi, cable, docker, tunnel := prefixes("192.168.1.10/24", "fd12::10/64"), prefixes("192.168.1.11/24"), prefixes("172.17.0.1/16"), prefixes("10.8.0.2/32")
	router, second := netip.MustParseAddr("192.168.1.1"), netip.MustParseAddr("192.168.1.254")
	links := [][]netip.Prefix{wifi, docker, tunnel}
	for name, test := range map[string]struct {
		target string
		links  [][]netip.Prefix
		from   string
		want   Where
	}{
		"its own network":            {"192.168.1.0/24", links, "", Where{true, 1, []netip.Addr{router}}},
		"one host of it":             {"192.168.1.20/32", links, "", Where{true, 1, []netip.Addr{router}}},
		"a range around it":          {"192.168.0.0/16", links, "", Where{true, 1, []netip.Addr{router}}},
		"IPv6, by the same router":   {"fd12::/64", links, "", Where{true, 1, []netip.Addr{router}}},
		"no router":                  {"172.17.0.0/16", links, "", Where{true, 1, nil}},
		"behind the router":          {"10.5.0.0/16", links, "192.168.1.10", Where{false, 0, []netip.Addr{router}}},
		"through a tunnel":           {"10.8.0.0/24", links, "10.8.0.2", Where{false, 0, nil}},
		"two interfaces, two routes": {"192.168.1.0/24", [][]netip.Prefix{wifi, cable}, "", Where{true, 2, []netip.Addr{router, second}}},
	} {
		gateways := []netip.Addr{router, router}
		if len(test.want.Gateways) == 2 {
			gateways = append(gateways, second)
		}
		got, err := whereIs(netip.MustParsePrefix(test.target), test.links, gateways, func(netip.Addr) (netip.Addr, error) { return netip.MustParseAddr(test.from), nil })
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v %v, want %+v", name, got, err, test.want)
		}
	}
	unreachable := errors.New("network is unreachable")
	if _, err := whereIs(netip.MustParsePrefix("10.5.0.0/16"), nil, nil, func(netip.Addr) (netip.Addr, error) { return netip.Addr{}, unreachable }); !errors.Is(err, unreachable) {
		t.Errorf("offline: %v", err)
	}
	if _, err := WhereIs(netip.MustParsePrefix("127.0.0.0/8")); err != nil {
		t.Errorf("this machine: %v", err)
	}
}

// Behind another router the names learned before are another network's.
func TestNamesEndWithTheNetwork(t *testing.T) {
	router := netip.MustParseAddr("192.168.1.1")
	d := &namer{known: map[string]*remembered{"3c:5a:b4:00:00:01": {}}, gateways: func() ([]netip.Addr, error) { return []netip.Addr{router}, nil }}
	see := func(card byte) {
		var table []neighbor
		if card != 0 {
			table = []neighbor{{ip: router, mac: net.HardwareAddr{0x3c, 0x5a, 0xb4, 0, 0, card}}}
		}
		d.wants(table, []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}, time.Now())
	}
	for _, card := range []byte{0, 0xf0, 0, 0xf0} {
		if see(card); len(d.known) != 1 {
			t.Fatal("forgotten in the same network")
		}
	}
	if see(0xf1); len(d.known) != 0 {
		t.Fatal("remembered in another network")
	}
}
