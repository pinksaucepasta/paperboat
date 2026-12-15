// Package machineloopback defines the local projection of canonical machine
// addresses assigned by the control plane.
package machineloopback

import (
	"errors"
	"net/netip"
	"strings"
)

const (
	DefaultCIDR   = "127.100.0.0/16"
	CanonicalCIDR = "127.100.0.0/16"
)

var canonicalPrefix = netip.MustParsePrefix(CanonicalCIDR)

// MachineHost reports whether the low 16 bits of address are a machine's: x.y.1.1 .. x.y.127.254. The rest of the
// /16 is reserved: x.y.0.0/24 for Paperboat's local services (the browser gateway at .0.1) and x.y.128.0/17 for
// agentless devices. The server allocates only this block (migration 565).
func MachineHost(address netip.Addr) bool {
	if !address.Is4() {
		return false
	}
	b := address.As4()
	return b[2] >= 1 && b[2] <= 127 && b[3] >= 1 && b[3] <= 254
}

// ServiceHost reports whether address is a published LAN service's local address: x.y.128.1 .. x.y.255.254, the
// reserved /17. The guard claims one per (OS user, account, service); the server's address is only preferred.
func ServiceHost(address netip.Addr) bool {
	if !address.Is4() {
		return false
	}
	b := address.As4()
	return b[2] >= 128 && b[3] >= 1 && b[3] <= 254
}

// LocalDNS is where the guard answers DNS for the local access domain (OS split DNS points that domain here).
var LocalDNS = netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 100, 0, 53}), 53)

// NormalizeCIDR accepts one complete, normalized 127.N/16 projection. 127.0/16
// remains reserved for conventional localhost use and 127.255/16 is excluded
// so the configurable range has unambiguous inclusive bounds.
func NormalizeCIDR(value string) (string, error) {
	value = strings.TrimSpace(value)
	prefix, err := netip.ParsePrefix(value)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 16 || prefix != prefix.Masked() {
		return "", errors.New("must be a normalized IPv4 prefix in the form 127.N.0.0/16")
	}
	octets := prefix.Addr().As4()
	if octets[0] != 127 || octets[1] < 1 || octets[1] > 254 {
		return "", errors.New("must use 127.1.0.0/16 through 127.254.0.0/16")
	}
	return prefix.String(), nil
}

func Prefix(value string) (netip.Prefix, error) {
	clean, err := NormalizeCIDR(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.ParsePrefix(clean)
}

// MapCanonical preserves the low 16 host bits of a server-assigned
// 127.100.x.y address while selecting the configured local /16.
func MapCanonical(address netip.Addr, cidr string) (netip.Addr, error) {
	prefix, err := Prefix(cidr)
	if err != nil {
		return netip.Addr{}, err
	}
	address = address.Unmap()
	if !address.Is4() || !canonicalPrefix.Contains(address) || !MachineHost(address) {
		return netip.Addr{}, errors.New("machine address is outside the machine block 127.100.1.1 - 127.100.127.254")
	}
	source := address.As4()
	base := prefix.Addr().As4()
	return netip.AddrFrom4([4]byte{base[0], base[1], source[2], source[3]}), nil
}
