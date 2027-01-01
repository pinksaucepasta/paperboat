package lanscan

import (
	"context"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// PortOrder is every TCP port in the order a full check asks them: the web and well-known ones first, so they show at
// once, then all the others shuffled, so that no range a device or firewall treats alike is hit in one run.
func PortOrder() (known, others []int) {
	known = slices.Concat(wire.WebPorts, ProbePorts)
	slices.Sort(known)
	known = slices.Compact(known)
	others = make([]int, 0, 65535-len(known))
	for port := 1; port <= 65535; port++ {
		if _, ok := slices.BinarySearch(known, port); !ok {
			others = append(others, port)
		}
	}
	rand.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
	return known, others
}

// The bounds of one call to the Mac's root service, which refuses anything over them.
const (
	SweepPart   = 256    // ports: done well inside the call's two minutes, at the slowest pace there is
	SweepAtOnce = 512    // connects at once
	SweepRate   = 20_000 // starts a second
)

// Sweepable is whether every port of addr may be asked: only a device with a private address on this machine's own
// networks, never this machine, a broadcast address or what Refused names.
func Sweepable(addr netip.Addr, own []netip.Prefix) bool {
	return Refused(addr, own) == "" && addr.Unmap().IsPrivate() && OnOwnNetwork(addr, own)
}

// SweepDial is the dial of a full check: a refused port is reported at once on every system.
var SweepDial = (&net.Dialer{Control: quickRefusal}).DialContext

type answer struct {
	port int
	took time.Duration
	err  error
}

type sweep struct {
	dial      func(context.Context, string, string) (net.Conn, error)
	addr      netip.Addr
	tempo     *Tempo
	open      map[int]bool
	done      chan answer
	exhausted int // connects this computer had no socket or port for
}

// SweepPorts returns which of ports accept a TCP connection on addr, in the order of ports, at the pace of tempo. A
// port nothing came back from is asked again, more patiently, once the device is known to answer.
func SweepPorts(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr netip.Addr, ports []int, tempo *Tempo) []int {
	// Room stays for pb's own connections.
	tempo.Max = max(1, min(tempo.Max, max(openFiles()/4, sweepFewest)))
	if tempo.InFlight < 1 || tempo.InFlight > tempo.Max {
		tempo.InFlight = min(sweepStart, tempo.Max)
	}
	s := &sweep{dial: dial, addr: addr, tempo: tempo, open: map[int]bool{}, done: make(chan answer, tempo.Max)}
	todo := ports
	for try := 1; len(todo) > 0 && ctx.Err() == nil; try++ {
		lost, dropped := s.pass(ctx, todo, try > 1)
		// While asking again still gets answers, the silence of the others proves nothing yet.
		if tempo.Mean == 0 || try > 1 && !dropped && len(lost) == len(todo) || try == sweepTries {
			break
		}
		todo = lost
	}
	var out []int
	for _, port := range ports {
		if s.open[port] {
			out = append(out, port)
		}
	}
	return out
}

func (s *sweep) attempt(ctx context.Context, port int, timeout time.Duration) answer {
	start := time.Now()
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	conn, err := s.dial(ctx, "tcp", netip.AddrPortFrom(s.addr, uint16(port)).String())
	if err == nil {
		_ = conn.Close()
	}
	return answer{port: port, took: time.Since(start), err: err}
}

// pass asks each of ports once. It returns the silent ones, and whether the device dropped connects meanwhile.
func (s *sweep) pass(ctx context.Context, ports []int, retry bool) (lost []int, dropped bool) {
	t := s.tempo
	queue := slices.Clone(ports)
	running := 0
	next := time.Now()
	pace := time.NewTimer(time.Hour) // one for the pass: reset before each wait
	defer pace.Stop()
	for {
		var a answer
		start := len(queue) > 0 && running < t.InFlight && ctx.Err() == nil
		if start {
			select {
			case a = <-s.done: // an answer that waits is taken in before the next start
				start = false
			default:
			}
		} else if running == 0 {
			return lost, dropped
		} else {
			a = <-s.done
		}
		if start {
			if t.PerSecond > 0 {
				next = next.Add(time.Second / time.Duration(t.PerSecond))
				if wait := time.Until(next); wait > 0 {
					pace.Reset(wait)
					select {
					case <-pace.C:
					case <-ctx.Done():
						continue
					}
				} else if wait < -50*time.Millisecond {
					next = time.Now() // no burst to catch up
				}
			}
			port, timeout := queue[0], t.timeout(retry)
			queue, running = queue[1:], running+1
			go func() { s.done <- s.attempt(ctx, port, timeout) }()
			continue
		}
		running--
		switch {
		case a.err == nil:
			s.open[a.port] = true
			t.answered(a.took)
		case isRefused(a.err):
			t.Refused = a.port
			t.answered(a.took)
		case isExhausted(a.err) && s.exhausted < 100: // says nothing about the port: fewer at once, and again
			s.exhausted++
			t.Max = max(1, running*9/10)
			t.InFlight = min(t.InFlight, t.Max)
			queue = append(queue, a.port)
		default:
			lost = append(lost, a.port)
			t.silent()
		}
		if t.due() && ctx.Err() == nil {
			dropping := false
			if t.doubts() {
				again := s.attempt(ctx, t.Refused, t.timeout(false))
				dropping = again.err != nil && !isRefused(again.err)
			}
			dropped = dropped || dropping
			t.decide(dropping)
		}
	}
}
