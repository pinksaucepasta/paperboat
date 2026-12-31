package splitdns

import (
	"cmp"
	"html/template"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// pageService is one row of Published services: what it is, and the address to open (URL) or else to copy (Text).
type pageService struct {
	Name, Kind, Text string
	URL              template.URL
}

// pageLink writes a name of the routes as the address the page shows and opens.
type pageLink func(host string) pageAddr

// publishedRows are the services of one machine that this viewer may use. listing is the server's, already filtered
// for the viewer; BlockedServices is deliberately not read, so nothing hints at the others. Each is one row with the one
// address the server put first: the short name when there is one. Where that name does not lead here, the next one does.
func publishedRows(listing api.MachineServicesMachine, domain string, routes map[string]BrowserRoute, phone bool, link pageLink) []pageService {
	alias := strings.ToLower(listing.Alias)
	base := alias + "." + domain
	var rows []pageService
	add := func(name, kind, host string, open bool) {
		addr := link(host)
		if !open {
			addr.URL = ""
		}
		rows = append(rows, pageService{Name: name, Kind: kind, Text: addr.Text, URL: addr.URL})
	}
	app := func(name string, port int, hosts ...string) {
		kind := "App, port " + strconv.Itoa(port)
		for _, at := range append(hosts, strconv.Itoa(port)+"."+base) {
			if route, ok := routes[at]; ok && route.MachineID == listing.MachineID && route.Port == port && route.ServiceID == "" {
				add(name, kind, at, true)
				return
			}
		}
		rows = append(rows, pageService{Name: name, Kind: kind, Text: net.JoinHostPort(link(hosts[0]).Text, strconv.Itoa(port))}) // a UDP port
	}
	for _, named := range listing.PortNames {
		if !slices.Contains(listing.TopLevelNames, named) { // a short name is listed under the machine too
			app(named.Name, named.Port, named.Name+"."+base)
		}
	}
	for _, named := range listing.TopLevelNames {
		app(named.Name, named.Port, named.Name+"."+domain, named.Name+"."+base)
	}
	for _, service := range listing.LANServices {
		host, open := shownHost(service, domain, routes)
		switch service.Kind {
		case wire.KindSubnet:
			rows = append(rows, pageService{Name: service.Name, Kind: "Network", Text: service.Target})
		case wire.KindHost:
			add(service.Name, "Device, "+service.Target, host, open)
		case wire.KindHostPort: // an App on a device of this machine's network
			add(service.Name, "App on "+service.Target, host, open)
		}
	}
	if listing.ExitNode {
		command := "pb exit use " + alias
		if phone {
			command = ""
		}
		rows = append(rows, pageService{Name: alias, Kind: "Exit node", Text: command})
	}
	return rows
}

// shownHost is the address to show for a service: the first of its names that leads to it here, or else the first one.
func shownHost(service api.LANService, domain string, routes map[string]BrowserRoute) (host string, routed bool) {
	for _, name := range service.Names {
		at := strings.ToLower(name) + "." + domain
		if routes[at].ServiceID == service.ID {
			return at, true
		}
		host = cmp.Or(host, at)
	}
	return host, false
}

// devicePageData is the page of a published device that serves no website at its name: the Apps published on it (the
// listing's Apps with its target) and the ports it lists, each at <port>.<device name>.
func devicePageData(domain string, device api.LANService, listing api.MachineServicesMachine, routes map[string]BrowserRoute, phone bool, link pageLink) pageData {
	host, _ := shownHost(device, domain, routes)
	data := pageData{Title: strings.TrimSuffix(host, "."+domain), Machine: true, Device: true}
	listing.PortNames, listing.TopLevelNames, listing.ExitNode = nil, nil, false
	listing.LANServices = slices.DeleteFunc(slices.Clone(listing.LANServices), func(s api.LANService) bool {
		return s.Kind != wire.KindHostPort || s.Target != device.Target
	})
	data.Services = publishedRows(listing, domain, routes, phone, link)
	for _, port := range wire.FirstTCPPorts(string(device.Ports), wire.MaxServicePorts) {
		number := strconv.Itoa(port)
		data.Ports = append(data.Ports, pagePort{Label: "Port " + number, Addrs: []pageAddr{link(number + "." + host)}})
	}
	return data
}

// pageLink writes the pages' links: under the ending the browser used, over https except on a phone that opened the
// page over http.
func (p *Proxy) pageLink(r *http.Request, ending string) pageLink {
	scheme := "https"
	if p.phone && r.TLS == nil {
		scheme = "http"
	}
	return func(host string) pageAddr { return nameAddr(scheme, p.withEnding(host, ending)) }
}

// serveMachinePage is the page of the machine named host, whose routed ports are services.
func (p *Proxy) serveMachinePage(w http.ResponseWriter, r *http.Request, host, ending string, services []string) {
	if !localPageRequest(w, r) {
		return
	}
	var listing api.MachineServicesMachine
	if p.listing != nil {
		listing, _ = p.listing(strings.TrimSuffix(host, "."+p.domain), "")
	}
	link := p.pageLink(r, ending)
	p.certCacheMu.RLock()
	data := machinePageData(host, p.domain, services, p.routes, link)
	data.Services = publishedRows(listing, p.domain, p.routes, p.phone, link)
	var first BrowserRoute
	if len(data.Ports) > 0 {
		first = p.routes[data.Ports[0].Host]
	}
	p.certCacheMu.RUnlock()
	tab, retry, _ := pageQuery(r.URL.RawQuery)
	data.show(tab)
	if first.MachineID != "" { // the page says whether the machine answers, over the dialer its ports use
		address := net.JoinHostPort(first.Address.String(), strconv.Itoa(first.Port))
		data.Reach = p.reach.check(r.Context(), first.MachineID, address, retry, p.dialContext).page()
	}
	writePage(w, r, data)
}

// serveDevicePage answers the name of a published device that lists neither 80 nor 443 with the device's page: its
// name has no website to open. It reports false, writing nothing, for every other request.
func (p *Proxy) serveDevicePage(w http.ResponseWriter, r *http.Request, host, ending string, route BrowserRoute) bool {
	if route.ServiceID == "" || p.listing == nil {
		return false
	}
	if port, _, _ := strings.Cut(host, "."); NumericBrowserLabel(port) {
		return false // <port>.<device>, also under a short name
	}
	alias, _, err := ParseBrowserHostname(host, p.domain)
	if err != nil {
		return false
	}
	listing, _ := p.listing(alias, route.MachineID)
	at := slices.IndexFunc(listing.LANServices, func(s api.LANService) bool { return s.ID == route.ServiceID && s.Kind == wire.KindHost })
	if at < 0 || wire.HasPort(string(listing.LANServices[at].Ports), 80) || wire.HasPort(string(listing.LANServices[at].Ports), 443) {
		return false
	}
	if !localPageRequest(w, r) {
		return true
	}
	p.certCacheMu.RLock()
	data := devicePageData(p.domain, listing.LANServices[at], listing, p.routes, p.phone, p.pageLink(r, ending))
	p.certCacheMu.RUnlock()
	tab, _, _ := pageQuery(r.URL.RawQuery)
	data.show(tab)
	writePage(w, r, data)
	return true
}

// listedPhoneMachine reports whether name is a machine the phone's listing names: its page exists with nothing routed.
func (p *Proxy) listedPhoneMachine(name string) bool {
	if !p.phone || p.listing == nil {
		return false
	}
	alias, label, err := ParseBrowserHostname(name, p.domain)
	if err != nil || label != "" {
		return false
	}
	_, ok := p.listing(alias, "")
	return ok
}
