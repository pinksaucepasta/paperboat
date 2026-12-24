package lanscan

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
)

// ProbePorts is the fixed short list a published host is checked on (CONTRACT v1.2): common services only, never a
// sweep.
var ProbePorts = []int{22, 80, 443, 445, 554, 631, 1883, 3000, 3306, 3389, 5000, 5001, 5432, 5900, 8000, 8080, 8123, 8443, 9000, 9100, 32400}

// udpQuestions are the UDP services a host can be asked about with one harmless question of their own protocol: an open
// UDP port says nothing by itself.
var udpQuestions = []struct {
	port     int
	question func() []byte
	answers  func(question, answer []byte) bool
}{
	{53, func() []byte { // DNS: the name servers of the root, RFC 1035
		return append(randomBytes(2), 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0, 1)
	}, func(question, answer []byte) bool {
		return len(answer) >= 12 && bytes.Equal(answer[:2], question[:2]) && answer[2]&0x80 != 0
	}},
	{123, func() []byte { // NTP: a client's request, RFC 5905
		packet := make([]byte, 48)
		packet[0] = 4<<3 | 3
		copy(packet[40:], randomBytes(8))
		return packet
	}, func(question, answer []byte) bool {
		return len(answer) >= 48 && answer[0]&7 == 4 && bytes.Equal(answer[24:32], question[40:48])
	}},
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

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

// Prober checks which ProbePorts accept a TCP connection on one published host, and which udpQuestions it answers.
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

// resolve is the address of host (an IP literal or a DNS name) on this machine, refused when any of its answers is
// one the LAN dialer never connects to.
func (p Prober) resolve(ctx context.Context, host string) (netip.Addr, error) {
	var addrs []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{literal}
	} else if nativeprivate.HostName(host) {
		resolveCtx, stop := context.WithTimeout(ctx, probeResolve)
		addrs, err = p.Lookup(resolveCtx, host)
		stop()
		if err != nil || len(addrs) == 0 {
			return netip.Addr{}, fmt.Errorf("resolve %s on this machine: %w", host, errors.Join(err, ErrRefusedTarget))
		}
	} else {
		return netip.Addr{}, fmt.Errorf("%w: %q is not an IP address or a host name", ErrRefusedTarget, host)
	}
	own, err := p.Interfaces()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, addr := range addrs {
		if reason := Refused(addr, own); reason != "" {
			return netip.Addr{}, fmt.Errorf("%w: %s is %s", ErrRefusedTarget, addr, reason)
		}
	}
	return addrs[0].Unmap(), nil
}

// Up reports whether host answers at all: a TCP connection to one of ports or ProbePorts that opens, or that the host
// itself refuses.
func (p Prober) Up(ctx context.Context, host string, ports []int) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, probeResolve+probePortTimeout)
	defer cancel()
	target, err := p.resolve(ctx, host)
	if err != nil {
		return false, err
	}
	try := slices.Concat(ports, ProbePorts)
	slices.Sort(try)
	try = slices.Compact(try)
	answered := make(chan bool, len(try))
	for _, port := range try {
		go func() {
			dialCtx, stop := context.WithTimeout(ctx, probePortTimeout)
			defer stop()
			conn, err := p.Dial(dialCtx, "tcp", netip.AddrPortFrom(target, uint16(port)).String())
			if err == nil {
				_ = conn.Close()
			}
			answered <- err == nil || neterr.Refused(err)
		}()
	}
	for range try {
		if <-answered {
			return true, nil
		}
	}
	return false, nil
}

// Probe resolves host (an IP literal or the DNS name of a published host service) on this machine, refuses it when
// any answer fails the LAN dialer's checks, then tries every port in ProbePorts on the first answer: at most 16 at a
// time, 1.5 s per port, 10 s in all. It returns the open TCP and UDP ports in ascending order.
func (p Prober) Probe(ctx context.Context, host string) (open, udp []int, err error) {
	ctx, cancel := context.WithTimeout(ctx, probeTotal)
	defer cancel()
	target, err := p.resolve(ctx, host)
	if err != nil {
		return nil, nil, err
	}
	var mu sync.Mutex
	slots := make(chan struct{}, probeConcurrency)
	var wg sync.WaitGroup
	try := func(found *[]int, port int, check func(context.Context, string) bool) {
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
			if !check(dialCtx, netip.AddrPortFrom(target, uint16(port)).String()) {
				return
			}
			mu.Lock()
			*found = append(*found, port)
			mu.Unlock()
		}()
	}
	for _, port := range ProbePorts {
		try(&open, port, func(ctx context.Context, address string) bool {
			conn, err := p.Dial(ctx, "tcp", address)
			return err == nil && conn.Close() == nil
		})
	}
	for _, ask := range udpQuestions {
		try(&udp, ask.port, func(ctx context.Context, address string) bool {
			conn, err := p.Dial(ctx, "udp", address)
			if err != nil {
				return false
			}
			defer conn.Close()
			question := ask.question()
			if deadline, ok := ctx.Deadline(); !ok || conn.SetDeadline(deadline) != nil {
				return false
			}
			if _, err = conn.Write(question); err != nil {
				return false
			}
			answer := make([]byte, 1500)
			n, err := conn.Read(answer)
			return err == nil && ask.answers(question, answer[:n])
		})
	}
	wg.Wait()
	slices.Sort(open)
	slices.Sort(udp)
	return open, udp, nil
}

// OnOwnNetwork reports whether addr, or the IPv4 address it reaches, is on a network this machine is attached to.
func OnOwnNetwork(addr netip.Addr, own []netip.Prefix) bool {
	return onOwnSubnet(lanaddr.Reached(addr), own)
}
