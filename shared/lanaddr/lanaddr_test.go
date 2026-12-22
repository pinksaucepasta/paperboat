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
		{"fec0::1", "", "private"},
		{"93.184.216.34", "", ""},
		{"2001:db8::1", "", ""},
		{"127.0.0.1", "loopback", "loopback"},
		{"127.100.128.1", "loopback", "loopback"},
		{"::1", "loopback", "loopback"},
		{"::ffff:127.0.0.1", "loopback", "loopback"},
		{"169.254.169.254", "metadata", "metadata"},
		{"::ffff:169.254.169.254", "metadata", "metadata"},
		{"fd00:ec2::254", "metadata", "metadata"},
		{"fd00:ec2::23", "metadata", "metadata"},
		{"fd20:ce::254", "metadata", "metadata"},
		{"fd00:c1::a9fe:a9fe", "metadata", "metadata"},
		{"fd00:42::42", "metadata", "metadata"},
		{"fd00:a9fe:a9fe::1", "metadata", "metadata"},
		{"100.100.100.200", "metadata", "metadata"},
		{"169.254.1.1", "link_local", "link_local"},
		{"fe80::1", "link_local", "link_local"},
		{"fe80::1%eth0", "invalid", "invalid"},
		{"0.0.0.0", "this_network", "this_network"},
		{"0.1.2.3", "this_network", "this_network"},
		{"::", "translated", "translated"},
		{"224.0.0.251", "multicast", "multicast"},
		{"ff02::1", "multicast", "multicast"},
		{"ff05::1", "multicast", "multicast"},
		{"255.255.255.255", "broadcast", "broadcast"},
		{"64:ff9b::a9fe:a9fe", "metadata", "metadata"},
		{"64:ff9b::c0a8:1", "", "private"},
		{"64:ff9b::808:808", "", ""},
		{"64:ff9b:1::808:808", "translated", "translated"},
		{"168.63.129.16", "metadata", "metadata"},
		{"240.0.0.1", "reserved", "reserved"},
		{"2002:a9fe:a9fe::1", "metadata", "metadata"},
		{"2002:c0a8:101::1", "", "private"},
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
	for cidr, want := range map[string]bool{"192.168.1.0/24": false, "100.100.0.0/16": true, "169.254.0.0/17": true, "10.0.0.0/16": false,
		"fd12::/48": false, "fd00:ec2::/64": true, "fe80::/64": true, "64:ff9b::/96": true, "2002:a00::/48": true, "127.0.0.0/24": true} {
		if got := BlockedRange(netip.MustParsePrefix(cidr)); got != want {
			t.Errorf("BlockedRange(%s) = %v, want %v", cidr, got, want)
		}
	}
	if _, blocked := Blocked(netip.Addr{}); !blocked {
		t.Fatal("the zero address is blocked")
	}
}
