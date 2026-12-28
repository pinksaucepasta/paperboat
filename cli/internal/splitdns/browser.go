package splitdns

import (
	"crypto/sha256"
	"errors"
	"net/netip"
	"strconv"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// BrowserGatewayIP is the loopback address the browser gateway listens on. The
// local access domain's DNS wildcard points here, never at a public edge.
const BrowserGatewayIP = "127.100.0.1"

// BrowserGatewayHostname keys the gateway's protected listener lease. It is not
// a DNS name: the browser namespace is the deployment's configured domain.
const BrowserGatewayHostname = "gateway.paperboat.invalid"

// BrowserRoute binds one browser hostname to an explicitly authorized service.
type BrowserRoute struct {
	Address   netip.Addr
	Port      int
	MachineID string
	// HTTPS makes the gateway speak TLS to the service (port 443, or a front desk set to https):
	// it sends the browser's hostname as SNI and skips certificate verification, because the hop
	// is inside Paperboat's encrypted connection (as tunnel origins do).
	HTTPS bool
	// ServiceID marks a published LAN service (<service>.<machine> or <service>): <port>.<its name> reaches any port
	// of it through its machine; Address is ServiceDialKey(ServiceID).
	ServiceID string
	// OnePort: the service is this one port (an app on another device): no other opens beside it.
	OnePort bool
}

// ServiceDialKey stands in for a LAN service's address in its route: connection pools are keyed by address and port, and
// the server's preferred addresses are unique per workspace only, so two workspaces' services can share one. The key is
// never dialed.
func ServiceDialKey(serviceID string) netip.Addr {
	sum := sha256.Sum256([]byte(serviceID))
	sum[0] = 0xfd
	return netip.AddrFrom16([16]byte(sum[:16]))
}

// BrowserHostname identifies an explicit browser service as <port>.<alias>.<suffix>.
// Services on one machine share a registrable browser site.
func BrowserHostname(aliasOrMachine string, port int, suffix string) (string, error) {
	var err error
	suffix, err = NormalizeBrowserDomain(suffix)
	if err != nil {
		return "", err
	}
	alias := strings.ToLower(strings.TrimSpace(aliasOrMachine))
	if !validLabel(alias) || port < 1 || port > 65535 {
		return "", errors.New("invalid browser service identity")
	}

	hostname := strconv.Itoa(port) + "." + alias + "." + suffix
	if _, _, err := ParseBrowserHostname(hostname, suffix); err != nil {
		return "", err
	}
	return hostname, nil
}

// ValidBrowserLabel reports whether label is one lowercase DNS label.
func ValidBrowserLabel(label string) bool { return validLabel(label) }

func validLabel(label string) bool {
	if len(label) < 1 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
		return false
	}
	for _, r := range label {
		if r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// BrowserWildcardPattern reserves one machine's application namespace.
func BrowserWildcardPattern(machine, domain string) (string, error) {
	base := machine + "." + domain
	parsed, label, err := ParseBrowserHostname(base, domain)
	if err != nil || label != "" || parsed == "gateway" {
		return "", errors.New("invalid browser proxy machine")
	}
	return "*." + base, nil
}

// ResolveBrowserRoute keeps numeric services and exact named aliases authoritative, including a top-level
// name (<name>.<domain>, no service label). A machine proxy accepts only a single nonnumeric application label.
func ResolveBrowserRoute(routes map[string]BrowserRoute, host, domain string) (BrowserRoute, bool) {
	if base, port, ok := ParseServicePortHostname(host, domain); ok {
		route, found := routes[base]
		if !found || route.ServiceID == "" || route.OnePort {
			return BrowserRoute{}, false
		}
		route.Port, route.HTTPS = port, wire.WebPortTLS(port)
		return route, true
	}
	machine, label, err := ParseBrowserHostname(host, domain)
	if err != nil {
		return BrowserRoute{}, false
	}
	if route, ok := routes[host]; ok {
		return route, true
	}
	if label == "" {
		return BrowserRoute{}, false
	}
	if NumericBrowserLabel(label) { // <port>.<service>, a LAN host with a workspace name
		route, ok := routes[machine+"."+domain]
		if !ok || route.ServiceID == "" || route.OnePort {
			return BrowserRoute{}, false
		}
		route.Port, _ = strconv.Atoi(label) // ParseBrowserHostname checked it
		route.HTTPS = wire.WebPortTLS(route.Port)
		return route, true
	}
	if strings.Contains(label, ".") {
		return BrowserRoute{}, false
	}
	route, ok := routes["*."+machine+"."+domain]
	return route, ok
}

// ParseServicePortHostname splits <port>.<service>.<machine>.<domain> (a canonical port above a non-numeric
// service label) into the service's name and the port.
func ParseServicePortHostname(host, domain string) (service string, port int, ok bool) {
	label, base, found := strings.Cut(host, ".")
	if !found || !NumericBrowserLabel(label) {
		return "", 0, false
	}
	port, err := strconv.Atoi(label)
	if err != nil || port < 1 || port > 65535 || label != strconv.Itoa(port) {
		return "", 0, false
	}
	if _, name, err := ParseBrowserHostname(base, domain); err != nil || name == "" || NumericBrowserLabel(name) {
		return "", 0, false
	}
	return base, port, true
}

func NumericBrowserLabel(label string) bool {
	if label == "" {
		return false
	}
	for _, c := range label {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
