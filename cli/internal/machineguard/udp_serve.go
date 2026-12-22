//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"net"
	"net/netip"
	"os"
)

// servePackets reads conn until it ends. Any other error belongs to one packet (an ICMP answer to an earlier one) and
// must not end the port for the other clients.
func servePackets(conn *net.UDPConn, handler func(netip.AddrPort, []byte)) error {
	buffer := make([]byte, 64<<10) // a whole packet: Windows fails a read that cuts one
	for failures := 0; ; {
		n, client, err := conn.ReadFromUDPAddrPort(buffer)
		switch {
		case err == nil:
			failures = 0
			handler(netip.AddrPortFrom(client.Addr().Unmap(), client.Port()), buffer[:n])
		case errors.Is(err, net.ErrClosed), errors.Is(err, os.ErrClosed):
			return net.ErrClosed
		default:
			if failures++; failures > 1000 {
				return err // the socket itself failed
			}
		}
	}
}
