// Package dnscap is the resolver every Paperboat dial looks names up with.
package dnscap

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"time"
)

// dnsServerWait caps how long one DNS server is waited for. The resolver's own 5 s per dead server, and again for the
// second address family with resolv.conf's single-request, made a lookup take 10 s behind a dead first nameserver:
// longer than the check that decides whether Paperboat is reachable. tailscaled races its upstreams instead
// (net/dns/resolver/forwarder.go); this keeps the system's order.
// shortcut: a server that needs over 3 s for every answer is skipped, race the servers if that is ever seen.
var dnsServerWait = 3 * time.Second // tests shorten it

// New is a resolver of its own (see shared/httptransport on joined lookups) with the cap. Only Go's own resolver dials
// (Linux); macOS and Windows ask the system.
func New() *net.Resolver { return &net.Resolver{Dial: dialServer} }

// Install gives the default resolver the cap too: a plain dial of a name (the relay's TCP fallback, magicsock) waited
// the resolver's 5 s per dead server.
func Install() { net.DefaultResolver.Dial = dialServer }

var (
	mutedMu sync.Mutex
	muted   = map[string]bool{} // DNS servers whose last query got no answer
)

// SilentServers lists, by address, the DNS servers that did not answer the last query this process sent them.
func SilentServers() []string {
	mutedMu.Lock()
	defer mutedMu.Unlock()
	var out []string
	for server, silent := range muted {
		if host, _, err := net.SplitHostPort(server); err == nil && silent {
			out = append(out, host)
		}
	}
	slices.Sort(out)
	return out
}

type cappedDNSConn struct {
	*net.UDPConn
	server string
	asked  time.Time
}

func (c cappedDNSConn) SetDeadline(t time.Time) error {
	if limit := time.Now().Add(dnsServerWait); t.IsZero() || t.After(limit) {
		t = limit
	}
	return c.UDPConn.SetDeadline(t)
}

func (c cappedDNSConn) Read(b []byte) (int, error) {
	n, err := c.UDPConn.Read(b)
	var timeout net.Error
	// A caller that gave the lookup less than a second says nothing about the server.
	if err == nil || errors.As(err, &timeout) && timeout.Timeout() && time.Since(c.asked) >= time.Second {
		mutedMu.Lock()
		muted[c.server] = err != nil
		mutedMu.Unlock()
	}
	return n, err
}

func dialServer(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if udp, ok := conn.(*net.UDPConn); ok {
		return cappedDNSConn{UDPConn: udp, server: address, asked: time.Now()}, err
	}
	return conn, err
}
