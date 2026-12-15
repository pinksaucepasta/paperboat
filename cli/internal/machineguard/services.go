//go:build linux || darwin || windows

package machineguard

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdns"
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

// dnsZone is what the local DNS server answers: every published service name with the addresses serving it (one
// per OS user that publishes it: DNS queries cannot be attributed to a user, and a client tries the next address
// when the firewall refuses one), under every local access domain; and the default domain the OS sends here. A
// name any OS user routes as a named port (a browser alias to a port) keeps the gateway answer: another user's
// service of the same name must not take it over. Registry lock held.
func (g *guardServer) dnsZone() (localdns.Zone, string) {
	zone := localdns.Zone{Services: map[string][]netip.Addr{}}
	gateway := map[string]bool{}
	for _, aliases := range g.aliases {
		for name, target := range aliases {
			if target != splitdns.BrowserGatewayHostname {
				gateway[name] = true
			}
		}
	}
	for _, names := range g.names {
		for name, ip := range names {
			address, err := netip.ParseAddr(ip)
			if err != nil || !validServiceAddress(address) || gateway[name] || slices.Contains(zone.Services[name], address) {
				continue
			}
			zone.Services[name] = append(zone.Services[name], address)
		}
	}
	for _, addrs := range zone.Services {
		slices.SortFunc(addrs, func(a, b netip.Addr) int { return a.Compare(b) })
	}
	loaded, err := loadBrowserDomains(g.cfg.StateDir)
	if err != nil {
		return zone, ""
	}
	for domain := range loaded.approved() {
		zone.Domains = append(zone.Domains, domain)
	}
	slices.Sort(zone.Domains)
	return zone, loaded.Default
}
