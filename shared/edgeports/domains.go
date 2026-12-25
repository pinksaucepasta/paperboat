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
		return fmt.Errorf("route base domains must not overlap: the runtime domain %q and the tunnel domain %q are equal or one is inside the other; change --runtime-domain (a sibling such as a name under a different parent works)", runtime, tunnel)
	}
	return nil
}

func domainsOverlap(a, b string) bool {
	// The server and edge accept lowercase names without a trailing dot only; compare the way they will read them.
	a, b = strings.TrimSuffix(strings.ToLower(a), "."), strings.TrimSuffix(strings.ToLower(b), ".")
	return a != "" && b != "" && (a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a))
}
