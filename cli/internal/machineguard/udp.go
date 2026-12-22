package machineguard

import (
	"net"
	"net/netip"
	"strconv"
)

// PacketListener is one protected UDP address. Packets name their local client; there is nothing to accept.
type PacketListener interface {
	// Serve hands every packet to handler until the listener ends. payload is valid only during the call.
	Serve(handler func(client netip.AddrPort, payload []byte)) error
	// Send answers a client from the protected address. It never blocks for long: a packet that does not fit is dropped.
	Send(client netip.AddrPort, payload []byte)
	Close() error
}

// ListenerKey names one listener, as ReleaseMachines takes it. TCP and UDP of one port are two listeners.
func ListenerKey(ip string, port int, udp bool) string {
	key := net.JoinHostPort(ip, strconv.Itoa(port))
	if udp {
		key += "/udp"
	}
	return key
}

func protocolField(udp bool) string {
	if udp {
		return "udp"
	}
	return ""
}
