package lanaddr

import (
	"net/netip"
	"testing"
)

func TestBlockedAndPublicOnly(t *testing.T) {
	for _, c := range []struct {
		addr      string
		lan, exit string // reason, "" when allowed
	}{
		{"192.168.1.10", "", "private"},
		{"10.0.0.1", "", "private"},
		{"172.16.0.1", "", "private"},
		{"100.64.0.1", "", "private"},
		{"fd12:3456::10", "", "private"},
		{"93.184.216.34", "", ""},
		{"2001:db8::1", "", ""},
		{"127.0.0.1", "loopback", "loopback"},
		{"127.100.128.1", "loopback", "loopback"},
		{"::1", "loopback", "loopback"},
		{"::ffff:127.0.0.1", "loopback", "loopback"},
		{"169.254.169.254", "metadata", "metadata"},
		{"::ffff:169.254.169.254", "metadata", "metadata"},
		{"fd00:ec2::254", "metadata", "metadata"},
		{"100.100.100.200", "metadata", "metadata"},
		{"169.254.1.1", "link_local", "link_local"},
		{"fe80::1", "link_local", "link_local"},
		{"fe80::1%eth0", "invalid", "invalid"},
		{"0.0.0.0", "this_network", "this_network"},
		{"0.1.2.3", "this_network", "this_network"},
		{"::", "translated", "translated"},
		{"224.0.0.251", "multicast", "multicast"},
		{"ff02::1", "link_local", "link_local"},
		{"ff05::1", "multicast", "multicast"},
		{"255.255.255.255", "broadcast", "broadcast"},
		{"64:ff9b::a9fe:a9fe", "translated", "translated"},
		{"2002:a9fe:a9fe::1", "translated", "translated"},
		{"::7f00:1", "translated", "translated"},
	} {
		ip := netip.MustParseAddr(c.addr)
		if got, _ := Blocked(ip); got != c.lan {
			t.Errorf("Blocked(%s) = %q, want %q", c.addr, got, c.lan)
		}
		if got, _ := PublicOnly(ip); got != c.exit {
			t.Errorf("PublicOnly(%s) = %q, want %q", c.addr, got, c.exit)
		}
	}
	if _, blocked := Blocked(netip.Addr{}); !blocked {
		t.Fatal("the zero address is blocked")
	}
}
