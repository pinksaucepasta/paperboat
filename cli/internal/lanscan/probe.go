package lanscan

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

// ProbePorts is the fixed short list a published host is checked on (CONTRACT v1.2): common services only, never a
// sweep.
var ProbePorts = []int{22, 80, 443, 445, 554, 631, 1883, 3000, 3306, 3389, 5000, 5001, 5432, 5900, 8000, 8080, 8123, 8443, 9000, 9100, 32400}

const (
	probeConcurrency = 16
	probePortTimeout = 1500 * time.Millisecond
	probeTotal       = 10 * time.Second
	probeResolve     = 3 * time.Second
)

// ErrRefusedTarget is a host this machine never connects to for Services.
var ErrRefusedTarget = errors.New("target refused on this machine")

// Refused names why addr may never be reached from this machine for a LAN service (loopback, link-local, metadata,
// multicast, broadcast, unspecified, this machine's own address or its network's broadcast), or returns "". An IPv4-mapped,
// NAT64 or 6to4 address is judged as the IPv4 address it reaches.
func Refused(addr netip.Addr, own []netip.Prefix) string {
	addr = lanaddr.Reached(addr)
	if refused(addr) {
		return "loopback, link-local, metadata, multicast, broadcast or unspecified"
	}
	if ownAddress(addr, own) {
		return "this machine's own address or its network's broadcast"
	}
	return ""
}

// Prober checks which ProbePorts accept a TCP connection on one published host.
type Prober struct {
	Lookup     func(ctx context.Context, host string) ([]netip.Addr, error)
	Interfaces func() ([]netip.Prefix, error)
	Dial       func(ctx context.Context, network, address string) (net.Conn, error)
}

// NewProber uses the system resolver, this machine's interfaces and a plain TCP dial.
func NewProber() Prober {
	return Prober{Lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	},
		Interfaces: InterfacePrefixes, Dial: (&net.Dialer{}).DialContext}
}

// Probe resolves host (an IP literal or the DNS name of a published host service) on this machine, refuses it when
// any answer fails the LAN dialer's checks, then tries every port in ProbePorts on the first answer: at most 16 at a
// time, 1.5 s per port, 10 s in all. It returns the open ports in ascending order.
func (p Prober) Probe(ctx context.Context, host string) ([]int, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTotal)
	defer cancel()
	var addrs []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{literal}
	} else if nativeprivate.HostName(host) {
		resolveCtx, stop := context.WithTimeout(ctx, probeResolve)
		addrs, err = p.Lookup(resolveCtx, host)
		stop()
		if err != nil || len(addrs) == 0 {
			return nil, fmt.Errorf("resolve %s on this machine: %w", host, errors.Join(err, ErrRefusedTarget))
		}
	} else {
		return nil, fmt.Errorf("%w: %q is not an IP address or a host name", ErrRefusedTarget, host)
	}
	own, err := p.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if reason := Refused(addr, own); reason != "" {
			return nil, fmt.Errorf("%w: %s is %s", ErrRefusedTarget, addr, reason)
		}
	}
	target := addrs[0].Unmap()
	var mu sync.Mutex
	var open []int
	slots := make(chan struct{}, probeConcurrency)
	var wg sync.WaitGroup
	for _, port := range ProbePorts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-slots }()
			dialCtx, stop := context.WithTimeout(ctx, probePortTimeout)
			defer stop()
			conn, err := p.Dial(dialCtx, "tcp", netip.AddrPortFrom(target, uint16(port)).String())
			if err != nil {
				return
			}
			_ = conn.Close()
			mu.Lock()
			open = append(open, port)
			mu.Unlock()
		}()
	}
	wg.Wait()
	slices.Sort(open)
	return open, nil
}

// OnOwnNetwork reports whether addr, or the IPv4 address it reaches, is on a network this machine is attached to.
func OnOwnNetwork(addr netip.Addr, own []netip.Prefix) bool {
	return onOwnSubnet(lanaddr.Reached(addr), own)
}
