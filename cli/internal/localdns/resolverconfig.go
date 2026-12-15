package localdns

import (
	"context"
	"errors"
	"net/netip"
)

// ResolverConfig is the OS split-DNS configuration that sends one local access domain, and only it, to this
// server: macOS /etc/resolver/<domain> (+ the lo0 alias of the server address), Linux systemd-resolved, Windows
// NRPT. NewResolverConfig is defined per OS (resolverconfig_<goos>.go).
//
// Apply makes the configuration exactly domain -> server, replacing an earlier domain's; it journals what it
// writes under the state directory first, so Remove (and an Apply after a crash) restores the system even when the
// guard died in between. Remove withdraws everything Apply wrote, including a crashed process's leftovers; with
// nothing applied it does nothing. A system it cannot configure (Linux without systemd-resolved) returns an error
// wrapping ErrResolverUnsupported; names then fall back to the domain's public wildcard and pb doctor says so.
//
// Prior art: teleport lib/vnet/osconfig_{darwin,linux,windows}.go, tailscale net/dns/{resolved,nrpt_windows,
// resolver_darwin}.go.
type ResolverConfig interface {
	Apply(ctx context.Context, domain string, server netip.Addr) error
	Remove(ctx context.Context) error
}

// ErrResolverUnsupported is a system without a split-DNS mechanism this package can configure.
var ErrResolverUnsupported = errors.New("this computer has no split DNS Paperboat can configure; published service names fall back to the public wildcard (use the service address)")
