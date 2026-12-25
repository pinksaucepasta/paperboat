package splitdns

import (
	"net/netip"
	"strings"
	"testing"
)

func TestOnlyGateway(t *testing.T) {
	for text, want := range map[string]bool{
		"127.100.0.1": true, "127.100.0.1 64:ff9b::7f64:1": true, "": false, "127.0.0.1": false, "127.100.0.1 192.0.2.7": false, "127.100.0.1 2001:db8::1": false, "::1": false,
	} {
		var addresses []netip.Addr
		for _, value := range strings.Fields(text) {
			addresses = append(addresses, netip.MustParseAddr(value))
		}
		if got := onlyGateway(addresses); got != want {
			t.Errorf("onlyGateway(%s) = %v", text, got)
		}
	}
}
