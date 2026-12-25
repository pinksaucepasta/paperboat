package splitdns

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
)

// NameLeadsHere asks resolver, this network's, whether name is the device that asks: a host of the user's own by that name keeps
// it. An IPv6-only network answers with the address inside its own prefix (RFC 6052), which still leads nowhere else.
func NameLeadsHere(ctx context.Context, resolver *net.Resolver, name string) (bool, error) {
	addresses, err := resolver.LookupNetIP(ctx, "ip", name+".")
	if missing := (*net.DNSError)(nil); errors.As(err, &missing) && missing.IsNotFound {
		return false, nil
	}
	return err == nil && onlyGateway(addresses), err
}

func onlyGateway(addresses []netip.Addr) bool {
	want := netip.MustParseAddr(BrowserGatewayIP).As4()
	for _, address := range addresses {
		if raw := address.Unmap().AsSlice(); !bytes.Equal(raw[len(raw)-4:], want[:]) {
			return false
		}
	}
	return len(addresses) > 0
}
