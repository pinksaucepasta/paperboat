package installation

import (
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// The settings that give the public names of an installation. Each may be under a domain of its own; PAPERBOAT_DOMAIN gives the
// defaults. The server reads them too.
const (
	BaseDomain    = "PAPERBOAT_DOMAIN"
	APIAddress    = "PAPERBOAT_PUBLIC_BASE_URL"
	ConsoleOrigin = "PAPERBOAT_BROWSER_LOGIN_ORIGIN"
	AdminOrigin   = "PAPERBOAT_ADMIN_ORIGIN"
	// StorageHost is the public name of the file storage pbh runs, TrackerHost that of the error tracker.
	StorageHost = "PAPERBOAT_STORAGE_HOST"
	TrackerHost = "PAPERBOAT_ERROR_TRACKER_HOST"

	TunnelDomain      = "PAPERBOAT_TUNNEL_BASE_DOMAIN"
	RuntimeDomain     = "PAPERBOAT_RUNTIME_BASE_DOMAIN"
	LocalAccessDomain = "PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN"
)

// PartsDomain is the domain that parts without a name of their own are named under: the API's host without its first label, or
// domain (PAPERBOAT_DOMAIN) when that leaves a single label or a public suffix (co.uk, vercel.app), which is nobody's own.
func PartsDomain(apiHost, domain string) string {
	apiHost = strings.TrimSuffix(strings.ToLower(apiHost), ".")
	_, parent, _ := strings.Cut(apiHost, ".")
	if net.ParseIP(apiHost) != nil || !strings.Contains(parent, ".") {
		return domain
	}
	if suffix, _ := publicsuffix.PublicSuffix(parent); suffix == parent {
		return domain
	}
	return parent
}

// CheckNames refuses one name for two parts, and a part's name in a domain whose names lead to tunnels or people's computers. Both
// maps are by setting; an empty name is none.
func CheckNames(parts, domains map[string]string) error {
	settings := slices.Sorted(maps.Keys(parts))
	for i, setting := range settings {
		host := parts[setting]
		if host == "" {
			continue
		}
		for _, other := range settings[:i] {
			if parts[other] == host {
				return fmt.Errorf("%s and %s both give the name %s: every part needs a name of its own", other, setting, host)
			}
		}
		for _, domainSetting := range slices.Sorted(maps.Keys(domains)) {
			if domain := domains[domainSetting]; domain != "" && (host == domain || strings.HasSuffix(host, "."+domain)) {
				return fmt.Errorf("%s gives the name %s, which is in the domain %s of %s: choose a name outside it", setting, host, domain, domainSetting)
			}
		}
	}
	return nil
}
