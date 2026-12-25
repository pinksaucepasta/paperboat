package dnsrecords

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// NameServers asks for the name servers of exactly one name; net.Resolver.LookupNS is one.
type NameServers func(ctx context.Context, name string) ([]*net.NS, error)

// ErrNoZone means that nobody serves the domain.
var ErrNoZone = errors.New("the domain has no name servers")

// Zone finds the zone that holds name: the closest name above it, or itself, with name servers. An ending such as com or co.uk is
// nobody's zone.
func Zone(ctx context.Context, lookup NameServers, name string) (zone string, nameServers []string, err error) {
	name = strings.TrimPrefix(clean(name), "*.")
	for at := name; strings.Contains(at, "."); _, at, _ = strings.Cut(at, ".") {
		if ending, icann := publicsuffix.PublicSuffix(at); ending == at && icann {
			break
		}
		found, err := lookup(ctx, at+".")
		var dnsErr *net.DNSError
		if err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
			return "", nil, fmt.Errorf("look up the name servers of %s: %w", at, err)
		}
		for _, ns := range found {
			nameServers = append(nameServers, clean(ns.Host))
		}
		if len(nameServers) > 0 {
			return at, nameServers, nil
		}
	}
	return "", nil, fmt.Errorf("%w: %s", ErrNoZone, name)
}
