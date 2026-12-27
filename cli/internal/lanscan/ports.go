package lanscan

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// sweepPortTimeout is how long one port of a full check may take to open: on a LAN an open port answers in
// milliseconds, and a device that drops packets would otherwise take hours.
const sweepPortTimeout = time.Second

// AllPorts is every TCP port, the web and well-known ones first: they are listed first, and kept when a device has more
// open ports than are listed.
func AllPorts() []int {
	out := slices.Concat(wire.WebPorts, ProbePorts)
	slices.Sort(out)
	out = slices.Compact(out)
	known := make(map[int]bool, len(out))
	for _, port := range out {
		known[port] = true
	}
	for port := 1; port <= 65535; port++ {
		if !known[port] {
			out = append(out, port)
		}
	}
	return out
}

// SweepPorts returns which of ports accept a TCP connection on addr, in the order of ports: at most parallel connects at
// once and perSecond started each second, so a small device is not overrun.
func SweepPorts(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr netip.Addr, ports []int, parallel, perSecond int) []int {
	open := make([]bool, len(ports))
	slots := make(chan struct{}, parallel)
	// Ten starts every tick: a timer for each connect would be finer than some systems tick.
	const burst = 10
	ticker := time.NewTicker(time.Second * burst / time.Duration(perSecond))
	defer ticker.Stop()
	var wg sync.WaitGroup
sweep:
	for index, port := range ports {
		if index > 0 && index%burst == 0 {
			select {
			case <-ctx.Done():
				break sweep
			case <-ticker.C:
			}
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			break sweep
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			dialCtx, stop := context.WithTimeout(ctx, sweepPortTimeout)
			defer stop()
			conn, err := dial(dialCtx, "tcp", netip.AddrPortFrom(addr, uint16(port)).String())
			if err == nil {
				open[index] = true
				_ = conn.Close()
			}
		}()
	}
	wg.Wait()
	var out []int
	for index, port := range ports {
		if open[index] {
			out = append(out, port)
		}
	}
	return out
}
