package edgeports

import (
	"fmt"
	"strings"
)

// CheckRouteDomains is the rule an edge's deployment config enforces at start: the runtime base domain must be
// neither equal to, inside nor above the preview or tunnel base domain, and the preview and tunnel domains may be
// equal but not nested. pbh install and a claim apply it first, so a node that could never start is refused with
// the settings to change instead of crash-looping. Empty domains are not checked.
func CheckRouteDomains(preview, tunnel, runtime string) error {
	if preview != tunnel && domainsOverlap(preview, tunnel) {
		return overlapError("preview", preview, "tunnel", tunnel)
	}
	if domainsOverlap(preview, runtime) {
		return overlapError("runtime", runtime, "preview", preview)
	}
	if domainsOverlap(tunnel, runtime) {
		return overlapError("runtime", runtime, "tunnel", tunnel)
	}
	return nil
}

func domainsOverlap(a, b string) bool {
	// The server and edge accept lowercase names without a trailing dot only; compare the way they will read them.
	a, b = strings.TrimSuffix(strings.ToLower(a), "."), strings.TrimSuffix(strings.ToLower(b), ".")
	return a != "" && b != "" && (a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a))
}

func overlapError(first, a, second, b string) error {
	return fmt.Errorf("route base domains must not overlap: the %s domain %q and the %s domain %q are equal or one is inside the other; change --%s-domain (a sibling such as a name under a different parent works)", first, a, second, b, first)
}
