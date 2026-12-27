//go:build linux || darwin || windows

package machineguard

import (
	"net/netip"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// Published LAN hosts are ordinary machine leases: a claim keyed service:<id> holds an address in 127.100.128.0/17,
// one listener per known port, its name <service>.<machine>.<domain>.
// A short name <service>.<domain> is published beside it.

// validServiceName admits <service>.<machine>.<domain>, a non-numeric service label (numbers are ports) above one
// machine name, and <address>.<machine>.<domain>, a published subnet's host (lanaddr.HostLabels).
func validServiceName(host, domain string) bool {
	if _, machine, ok := lanaddr.CutHostLabels(host); ok {
		return validName(machine, domain)
	}
	label, machine, ok := strings.Cut(host, ".")
	return ok && splitdns.ValidBrowserLabel(label) && !splitdns.NumericBrowserLabel(label) && validName(machine, domain)
}

// shortServiceName is the short name <service>.<domain> of the LAN host whose listener goes by host
// (<service>.<machine>.<domain>), "" for any other listener.
func shortServiceName(host, ip string) string {
	label, base, _ := strings.Cut(host, ".")
	_, domain, _ := strings.Cut(base, ".")
	if !validServiceAddressText(ip) || !validServiceName(host, domain) || splitdns.NumericBrowserLabel(label) {
		return ""
	}
	return label + "." + domain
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
