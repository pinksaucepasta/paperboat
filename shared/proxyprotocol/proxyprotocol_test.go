package proxyprotocol

import (
	"encoding/hex"
	"net/netip"
	"testing"
)

func TestV2(t *testing.T) {
	const signature = "0d0a0d0a000d0a515549540a"
	for name, c := range map[string]struct{ client, target, want string }{
		"IPv4": {"192.0.2.1:4660", "127.0.0.1:53", signature + "21" + "12" + "000c" + "c0000201" + "7f000001" + "1234" + "0035"},
		"IPv6": {"[2001:db8::1]:4660", "127.0.0.1:53", signature + "21" + "22" + "0024" + "20010db8000000000000000000000001" + "00000000000000000000ffff7f000001" + "1234" + "0035"},
	} {
		if got := hex.EncodeToString(V2(Datagram, netip.MustParseAddrPort(c.client), netip.MustParseAddrPort(c.target))); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}
