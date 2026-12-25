package httptransport

import (
	"context"
	"net"
	"time"
)

// DialIPv4First is how edges and relays dial the control plane: it compares the address their reports come from with their public one,
// and a home server's IPv4 address is the one that changes and that people are given first. Any other address follows after 3 s.
func DialIPv4First(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	first, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if conn, err := dialer.DialContext(first, "tcp4", address); err == nil {
		return conn, nil
	}
	return dialer.DialContext(ctx, network, address)
}
