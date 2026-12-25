// Package proxyprotocol writes the PROXY protocol v2 header that tells a service who the client in front of a proxy is
// (https://www.haproxy.org/download/2.8/doc/proxy-protocol.txt, section 2.2).
package proxyprotocol

import (
	"encoding/binary"
	"net/netip"
)

// Signature starts every v2 header.
const Signature = "\r\n\r\n\x00\r\nQUIT\n"

// Transport is how the client reached the proxy.
type Transport byte

const (
	Stream   Transport = 1 // TCP
	Datagram Transport = 2 // UDP
)

// V2 is the header for a connection or packet from client to target. Both addresses are written in the client's
// family: a target of the other one is mapped into IPv6, or left empty in IPv4.
func V2(transport Transport, client, target netip.AddrPort) []byte {
	source, destination := client.Addr(), target.Addr()
	family := byte(0x10) // IPv4
	if source.Is6() {
		family = 0x20
		destination = netip.AddrFrom16(destination.As16())
	} else if !destination.Is4() {
		destination = netip.IPv4Unspecified()
	}
	header := append([]byte(Signature), 0x21, family|byte(transport))
	addresses := append(source.AsSlice(), destination.AsSlice()...)
	header = binary.BigEndian.AppendUint16(header, uint16(len(addresses)+4))
	header = append(header, addresses...)
	header = binary.BigEndian.AppendUint16(header, client.Port())
	return binary.BigEndian.AppendUint16(header, target.Port())
}
