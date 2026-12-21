//go:build linux || darwin || windows

package machineguard

import (
	"net/netip"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Published LAN services (CONTRACT §5, v1.2) are ordinary machine leases: a claim keyed service:<id> holds an
// address in 127.100.128.0/17, one listener per known port, its name <service>.<machine>.<domain>.

// validServiceName admits <service>.<machine>.<domain>: a non-numeric service label (numbers are ports) above one
// machine name.
func validServiceName(host, domain string) bool {
	label, machine, ok := strings.Cut(host, ".")
	return ok && splitdns.ValidBrowserLabel(label) && !splitdns.NumericBrowserLabel(label) && validName(machine, domain)
}

func validServiceAddressText(ip string) bool {
	address, err := netip.ParseAddr(ip)
	return err == nil && validServiceAddress(address)
}

// validLeaseName pairs a listener's name with its address: a machine name with a machine address, a service name
// with a service address.
func validLeaseName(name, ip, domain, cidr string) bool {
	if validServiceName(name, domain) {
		return validServiceAddressText(ip)
	}
	return validName(name, domain) && validAddressInCIDR(ip, cidr)
}
