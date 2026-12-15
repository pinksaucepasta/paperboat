package localdaemon

import (
	"fmt"
	"net/netip"
	"runtime"
	"testing"
)

func TestManagedSSHLANPrefixesKeepsValidSortedUniqueBoundedSubnets(t *testing.T) {
	if got := managedSSHLANPrefixes(nil); got != nil {
		t.Fatalf("no source: %v", got)
	}
	got := managedSSHLANPrefixes(func() []netip.Prefix {
		return []netip.Prefix{
			netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("10.1.2.3/16"),
			netip.MustParsePrefix("fd00:1:2::/48"), netip.MustParsePrefix("fd00::/32"), {}, netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("192.168.1.0/24"),
		}
	})
	if fmt.Sprint(got) != "[10.1.0.0/16 192.168.1.0/24 fd00:1:2::/48]" {
		t.Fatalf("got %v", got)
	}
	got = managedSSHLANPrefixes(func() []netip.Prefix {
		var many []netip.Prefix
		for third := range managedSSHMaxLANPrefixes + 10 {
			many = append(many, netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 1, byte(third), 0}), 24))
		}
		return many
	})
	if len(got) != managedSSHMaxLANPrefixes || got[0].String() != "10.1.0.0/24" {
		t.Fatalf("bounded list: %d %v", len(got), got[:1])
	}
}

func TestManagedSSHProxyCommandForQuotesThePathForThisOS(t *testing.T) {
	if runtime.GOOS == "windows" {
		if got := ManagedSSHProxyCommandFor(`C:\Program Files\Paperboat\pb.exe`); got != `"//?/C:/Program Files/Paperboat/pb.exe" __ssh-proxy --host %h --port %p --user "%r"` {
			t.Fatalf("got %s", got)
		}
		return
	}
	if got := ManagedSSHProxyCommandFor("/opt/paper boat/pb"); got != `"/opt/paper boat/pb" __ssh-proxy --host %h --port %p --user "%r"` {
		t.Fatalf("got %s", got)
	}
}
