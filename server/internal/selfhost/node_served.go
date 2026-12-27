package selfhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
)

// AuthoritativeServed waits, at most 15 s, until every nameserver of domain answers name with exactly addresses. A
// resolver that asks earlier caches the zone wildcard's answer for its TTL (release 2026.12.05.2). Prior art: certmagic
// dnsutil.go checkAuthoritativeNss, lego's DNS-01 propagation pre-check.
func AuthoritativeServed(ctx context.Context, domain, name string, addresses []string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	servers, err := zoneServers(ctx, net.DefaultResolver.LookupNS, domain)
	if err != nil {
		return err
	}
	client := &dns.Client{Timeout: 3 * time.Second}
	return servedBy(ctx, servers, name, addresses, func(ctx context.Context, s string, m *dns.Msg) (*dns.Msg, error) {
		r, _, err := client.ExchangeContext(ctx, m, s)
		return r, err
	})
}

// zoneServers are the nameservers of the zone that holds domain: a name such as boat.example.com has none of its own.
func zoneServers(ctx context.Context, lookup dnsrecords.NameServers, domain string) ([]string, error) {
	_, servers, err := dnsrecords.Zone(ctx, lookup, domain)
	if err != nil {
		_, servers, err = dnsrecords.Zone(ctx, lookup, domain) // one retry: a resolver hiccup, not the node
	}
	if err != nil {
		return nil, errors.Join(&JoinError{"join_unreachable", fmt.Sprintf("Paperboat can’t find the nameservers of %s. Check that this server can look up names on the internet, then try again.", domain)}, err)
	}
	for i, server := range servers {
		servers[i] = net.JoinHostPort(server, "53")
	}
	return servers, nil
}

// servedBy polls each nameserver for name's A and AAAA (no recursion) until all answer exactly addresses or ctx ends.
func servedBy(ctx context.Context, servers []string, name string, addresses []string, exchange func(context.Context, string, *dns.Msg) (*dns.Msg, error)) error {
	want := map[uint16][]string{dns.TypeA: {}, dns.TypeAAAA: {}}
	for _, a := range addresses {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return fmt.Errorf("node address %q: %w", a, err)
		}
		t := map[bool]uint16{true: dns.TypeA, false: dns.TypeAAAA}[ip.Is4()]
		want[t] = append(want[t], ip.String())
	}
	last := ""
	for {
		served := true
		for _, server := range servers {
			for t, values := range want {
				m := new(dns.Msg).SetQuestion(dns.Fqdn(name), t)
				m.RecursionDesired = false
				r, err := exchange(ctx, server, m)
				got := []string{}
				if err == nil && r.Rcode != dns.RcodeSuccess { // SERVFAIL or REFUSED is no answer, not "no record"
					err = fmt.Errorf("rcode %s", dns.RcodeToString[r.Rcode])
				}
				for _, rr := range answer(r) {
					if strings.EqualFold(rr.Header().Name, dns.Fqdn(name)) { // the name's own records, not a CNAME target's
						if a, ok := rr.(*dns.A); ok && t == dns.TypeA {
							got = append(got, a.A.String())
						} else if a, ok := rr.(*dns.AAAA); ok && t == dns.TypeAAAA {
							got = append(got, a.AAAA.String())
						}
					}
				}
				slices.Sort(got)
				if slices.Sort(values); err != nil || !slices.Equal(got, values) {
					served, last = false, fmt.Sprintf("%s answers %s %v, want %v (error %v)", server, dns.TypeToString[t], got, values, err)
				}
			}
		}
		if served {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %s is not served by its zone's nameservers yet (%s); retry the enrolment in a minute", ErrIngress, name, last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func answer(r *dns.Msg) []dns.RR {
	if r == nil {
		return nil
	}
	return r.Answer
}
