//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The full check of one device's TCP ports, one device at a time (LANRequests.Check). One somebody waits for goes as
// fast as the device keeps up (lanscan.Tempo); one by itself stays gentle enough for an old printer.
var (
	lanOpenedTempo = lanscan.Tempo{Max: lanscan.SweepAtOnce, PerSecond: lanscan.SweepRate}
	lanSlowTempo   = lanscan.Tempo{Max: 16, PerSecond: 100} // about eleven minutes a device
)

const (
	lanOpenedChunk, lanSlowChunk = 1024, 512 // ports between two looks at whether the device is still there
	lanCheckGoneAfter            = 2         // looks in a row without it
	lanUsedAtOnce                = 64        // reached ports waiting to be reported
	lanUsedRemembered            = 4096
)

type lanCheck struct {
	request wire.ProbeRequest
	cancel  context.CancelFunc
}

// startCheck runs request unless a check is under way; one somebody waits for takes the place of one that runs by itself.
func (s *lanRequestService) startCheck(ctx context.Context, request wire.ProbeRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if running := s.checking; running != nil {
		if !request.Urgent || running.request.Urgent {
			return // it is offered again with the next fetch
		}
		running.cancel()
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	check := &lanCheck{request: request, cancel: cancel}
	s.checking = check
	s.watching.Go(func() {
		defer safego.Report()
		defer cancel()
		open, err := s.checkPorts(ctx, request)
		s.mu.Lock()
		if s.checking == check {
			s.checking = nil
		}
		s.mu.Unlock()
		if ctx.Err() != nil {
			return // replaced, or shutting down
		}
		report := wire.ProbeReport{ServiceID: request.ServiceID, Target: request.Target, RequestedAt: request.RequestedAt, Full: true,
			OpenPorts: append([]int{}, open[:min(len(open), wire.MaxListedPorts)]...), OpenUDPPorts: []int{}, More: len(open) > wire.MaxListedPorts, Error: failureText(err)}
		send, stop := context.WithTimeout(ctx, lanWatchEvery)
		defer stop()
		if err := s.report(send, func(operation string) error {
			return s.client.ReportLANDiscovery(send, operation, wire.DiscoveryReport{Probe: &report})
		}); err != nil {
			diagnosticlog.TryWarn("the open ports of a published device could not be reported", "error", err)
		}
	})
}

// checkPorts is every open TCP port of the request's device, the web and well-known ones first. Only a device with a private
// address on this machine's own networks is checked like this (lanscan.Sweepable): anything else is somebody else's machine.
func (s *lanRequestService) checkPorts(ctx context.Context, request wire.ProbeRequest) ([]int, error) {
	addr, err := s.targetAddr(ctx, request.Target)
	if err != nil {
		return nil, err
	}
	own, err := s.interfaces()
	if err != nil {
		return nil, err
	}
	if !lanscan.Sweepable(addr, own) {
		return nil, fmt.Errorf("%w: only a device with a private address on this machine's own networks has all its ports checked", lanscan.ErrRefusedTarget)
	}
	tempo, size := lanSlowTempo, lanSlowChunk
	if request.Urgent {
		tempo, size = lanOpenedTempo, lanOpenedChunk
	}
	known, others := lanscan.PortOrder()
	var open []int
	gone := 0
	for index, chunk := range append([][]int{known}, slices.Collect(slices.Chunk(others, size))...) {
		found, err := s.sweep(ctx, addr.Unmap(), chunk, &tempo)
		if err != nil {
			return nil, err
		}
		if index == 0 && request.Urgent {
			for _, port := range found {
				s.reached(request.Target, port) // listed now, not when every port has been asked
			}
		}
		open = append(open, found...)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if s.there(ctx, addr.Unmap(), request.Target, open) {
			gone = 0
		} else if gone++; gone >= lanCheckGoneAfter {
			return nil, errors.New("the device stopped answering")
		}
	}
	// The others were asked in no order: listed ascending, so that too many are cut at the same place every time.
	listed := 0
	for listed < len(open) && slices.Contains(known, open[listed]) {
		listed++
	}
	slices.Sort(open[listed:])
	return open, nil
}

// there reports whether the device still answers: a connection, or at least the neighbour table holding its card.
func (s *lanRequestService) there(ctx context.Context, addr netip.Addr, target string, open []int) bool {
	if up, err := s.up(ctx, target, open[:min(len(open), wire.MaxWakePorts)]); err == nil && up {
		return true
	}
	mac, err := s.neighbor(ctx, addr)
	return err == nil && mac != ""
}

// reached takes a port this machine just connected to on a published or found device. It never delays the connection.
func (s *lanRequestService) reached(target string, port int) {
	select {
	case s.used <- wire.UsedPort{Target: target, Port: port}:
	default: // the next connection says it again
	}
}

// reportUsed tells the server each reached port once, so one that nothing listed yet joins the list.
func (s *lanRequestService) reportUsed(ctx context.Context) {
	told := map[wire.UsedPort]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case used := <-s.used:
			if told[used] {
				continue
			}
			if err := s.report(ctx, func(operation string) error {
				return s.client.ReportLANDiscovery(ctx, operation, wire.DiscoveryReport{Used: &used})
			}); err != nil {
				diagnosticlog.TryWarn("a port in use on a published device could not be reported", "error", err)
				continue
			}
			if len(told) >= lanUsedRemembered {
				clear(told)
			}
			told[used] = true
		}
	}
}
