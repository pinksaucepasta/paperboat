package dnscap

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// lookupWait bounds the lookup of a probed name: enough to pass dead DNS servers, each waited for dnsServerWait.
	lookupWait = 10 * time.Second
	maxDialed  = 8 // addresses of one name dialed at once
)

// lookup asks the system; tests replace it.
var lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return New().LookupNetIP(ctx, "ip", host)
}

// Addresses is where to dial host without a connection's TLS to verify it: an IP literal itself, else the address the
// name last verified at (Cached), else a lookup with its own bound.
func Addresses(ctx context.Context, host string) ([]netip.Addr, error) {
	if address, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{address}, nil
	}
	if kept := Cached(host); kept.IsValid() {
		return []netip.Addr{kept}, nil
	}
	return resolveBounded(ctx, host)
}

func resolveBounded(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupWait)
	defer cancel()
	addresses, err := lookup(ctx, host)
	if err == nil && len(addresses) == 0 {
		err = &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	return addresses, err
}

// ConnectTime is how long a TCP connect to address (host:port) takes. The name is resolved first, outside the measured
// time and timeout, so a slow DNS server does not make a relay or edge look slow or dead. A kept address that does not
// connect is looked up again: the host may have moved.
// A nil dial is a plain TCP connect; tests pass their own.
func ConnectTime(ctx context.Context, address string, timeout time.Duration, dial func(context.Context, string) error) (time.Duration, error) {
	if dial == nil {
		dial = dialTCP
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return 0, err
	}
	addresses, err := Addresses(ctx, host)
	if err != nil {
		return 0, err
	}
	took, err := firstConnect(ctx, addresses, port, timeout, dial)
	if kept := Cached(host); err != nil && kept.IsValid() && ctx.Err() == nil {
		if found, lookupErr := resolveBounded(ctx, host); lookupErr == nil {
			return firstConnect(ctx, found, port, timeout, dial)
		}
	}
	return took, err
}

func dialTCP(ctx context.Context, address string) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

// firstConnect dials every address at once and times the first connection.
func firstConnect(ctx context.Context, addresses []netip.Addr, port string, timeout time.Duration, dial func(context.Context, string) error) (time.Duration, error) {
	addresses = addresses[:min(len(addresses), maxDialed)]
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		took time.Duration
		err  error
	}
	results := make(chan result, len(addresses))
	started := time.Now()
	for _, a := range addresses {
		target := net.JoinHostPort(a.Unmap().String(), port)
		go func() {
			defer safego.Report()
			err := dial(ctx, target)
			results <- result{time.Since(started), err}
		}()
	}
	var failed []error
	for range addresses {
		r := <-results
		if r.err == nil {
			return r.took, nil
		}
		failed = append(failed, r.err)
	}
	return 0, errors.Join(failed...)
}
