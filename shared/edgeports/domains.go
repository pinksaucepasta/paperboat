package edgeports

import (
	"fmt"
	"strings"
)

// CheckRouteDomains is the rule an edge's deployment config enforces at start: the runtime base domain must be
// neither equal to, inside nor above the tunnel base domain. pbh install and a claim apply it first, so a node that could never start is refused with
// the settings to change instead of crash-looping. Empty domains are not checked.
func CheckRouteDomains(tunnel, runtime string) error {
	if domainsOverlap(tunnel, runtime) {
		return fmt.Errorf("the runtime domain %q and the tunnel domain %q must not overlap (be equal, or one inside the other): give them separate names, for example under different parents", runtime, tunnel)
	}
	return nil
}

// CheckTargetDomain refuses a domain for the names customer DNS records point at that shares names with a domain Paperboat's nodes serve:
// those names may lead to a customer's own node, which could then get certificates for them.
func CheckTargetDomain(target string, served ...string) error {
	for _, domain := range served {
		if domainsOverlap(target, domain) {
			return fmt.Errorf("the domain of customers' DNS targets %q and the domain %q must not overlap (be equal, or one inside the other)", target, domain)
		}
	}
	return nil
}

func domainsOverlap(a, b string) bool {
	// The server and edge accept lowercase names without a trailing dot only; compare the way they will read them.
	a, b = strings.TrimSuffix(strings.ToLower(a), "."), strings.TrimSuffix(strings.ToLower(b), ".")
	return a != "" && b != "" && (a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a))
}
