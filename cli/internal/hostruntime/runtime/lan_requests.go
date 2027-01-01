//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	lanRequestPoll  = 30 * time.Second // while the machine-events loop is unhealthy
	lanWakesPerPull = 16
	lanProbesAtOnce = 4
	lanMACsAtOnce   = 64
	lanMACEvery     = time.Minute
	lanMACWait      = 10 * time.Second
	lanWakeEvery    = 10 * time.Second
	lanWakeWait     = 2 * time.Minute // how long a woken device has to answer
)

// lanRequestService runs the LAN work the server queues for this machine (topic lan_requests): discovery (neighbour
// table + mDNS, optional warm), Wake-on-LAN and the common-port check of a published host. Results go back on
// POST /v1/runtime-discoveries; nothing answers a magic packet, so a wake's result is whether the device came on.
// It also learns the MAC of published hosts that have none, so they can be woken later.
type lanRequestService struct {
	client      *api.Client
	operationID func() (string, error)
	events      *machineevents.Subscription
	scan        func(ctx context.Context, warm bool) ([]wire.Neighbor, error)
	probe       func(ctx context.Context, host string) (tcp, udp []int, err error)
	wake        func(mac net.HardwareAddr, target netip.Addr) error
	lookup      func(ctx context.Context, host string) ([]netip.Addr, error)
	neighbor    func(ctx context.Context, target netip.Addr) (string, error)
	up          func(ctx context.Context, host string, ports []int) (bool, error)
	online      func() bool // the control plane is reachable; nil: assume so

	sweep      func(ctx context.Context, addr netip.Addr, ports []int, tempo *lanscan.Tempo) ([]int, error)
	interfaces func() ([]netip.Prefix, error)

	where func(target netip.Prefix) (lanscan.Where, error)

	networks lanNetworks
	scanning sync.Mutex
	lan      lanWatch
	used     chan wire.UsedPort
	checking *lanCheck // under mu

	mu      sync.Mutex
	unknown []wire.MACRequest // published hosts whose MAC the server does not have, from the last fetch
	watch   wire.LANWatch     // what to look for by itself, from the last fetch
	run     context.Context   // what Start runs in
	cancel  context.CancelFunc
	done    chan struct{}

	watches  map[string]context.CancelFunc // by service: the wakes whose device is being waited for
	watching sync.WaitGroup
}

func newLANRequestService(base *url.URL, transport http.RoundTripper, credentials api.MachineAuthSource, operationID func() (string, error), events *machineevents.Hub) *lanRequestService {
	// The scan itself is bounded by lanscan.MaxDuration; requests by the client timeout.
	client := api.New(base.String(), clientconfig.Credential{}, &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: rejectRuntimePolicyRedirect})
	client.SetMachineAuth(credentials)
	prober := lanscan.NewProber()
	prober.Dial = dialLAN
	subscription := events.Subscribe(machineevents.TopicLANRequests)
	service := &lanRequestService{client: client, operationID: operationID, events: subscription, online: subscription.Healthy, scan: scanLAN, probe: prober.Probe, wake: wakeLAN, neighbor: macOf, up: prober.Up, interfaces: lanscan.InterfacePrefixes, where: lanscan.WhereIs, used: make(chan wire.UsedPort, lanUsedAtOnce),
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}, done: make(chan struct{})}
	service.sweep = service.sweepHere
	return service
}

func (s *lanRequestService) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil || s.cancel != nil {
		return ErrProductionInvalid
	}
	run, cancel := context.WithCancel(context.Background())
	s.run, s.cancel = run, cancel
	go func() {
		defer safego.Report()
		defer close(s.done)
		defer s.stopWatches()
		var learner sync.WaitGroup
		defer learner.Wait()
		learner.Go(func() {
			defer safego.Report()
			s.watchLoop(run)
		})
		learner.Go(func() {
			defer safego.Report()
			s.reportUsed(run)
		})
		learner.Go(func() {
			defer safego.Report()
			s.learnMACs(run)
		})
		failures := 0
		for {
			pass, stop := context.WithTimeout(run, 5*time.Minute) // ≥ 16 wakes, one fetch of port checks, one scan and their reports
			more, err := s.pull(pass)
			stop()
			if more && err == nil {
				failures = 0
				continue // a scan can queue more checks than one fetch hands out
			}
			interval := lanRequestPoll
			if err != nil {
				failures++
				interval = backoff.Retry(failures, lanRequestPoll, 15*time.Minute)
				diagnosticlog.TryWarn("LAN requests (discovery, wake, port check) could not be completed; retrying", "error", err)
			} else {
				failures = 0
			}
			wait := s.events.Wait
			if err != nil {
				wait = s.events.Retry
			}
			if !wait(run, interval) {
				return
			}
		}
	}()
	return nil
}

func (s *lanRequestService) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return nil
	}
}

// runProbes checks hosts' common ports, a few hosts at once, and reports each.
func (s *lanRequestService) runProbes(ctx context.Context, probes []wire.ProbeRequest) error {
	results := make([]error, len(probes))
	slots := make(chan struct{}, lanProbesAtOnce)
	var wg sync.WaitGroup
	for i, probe := range probes {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer safego.Report()
			defer wg.Done()
			defer func() { <-slots }()
			open, udp, err := s.probe(ctx, probe.Target)
			report := wire.DiscoveryReport{Probe: &wire.ProbeReport{ServiceID: probe.ServiceID, Target: probe.Target, RequestedAt: probe.RequestedAt, OpenPorts: append([]int{}, open...), OpenUDPPorts: append([]int{}, udp...), Error: failureText(err)}}
			if err == nil {
				report.Probe.MAC = s.macOf(ctx, probe.Target)
			}
			results[i] = s.report(ctx, func(operation string) error { return s.client.ReportLANDiscovery(ctx, operation, report) })
		}()
	}
	wg.Wait()
	return errors.Join(results...)
}

// pull fetches the queued work and runs it: wakes first (instant), then port checks, then the discovery scan. more: it
// ran checks, so others may be waiting.
func (s *lanRequestService) pull(ctx context.Context) (more bool, resultErr error) {
	operation, err := s.operationID()
	if err != nil {
		return false, err
	}
	requests, err := s.client.MachineLANRequests(ctx, operation)
	if err != nil {
		return false, fmt.Errorf("fetch the queued LAN requests: %w", err)
	}
	s.mu.Lock()
	s.unknown = requests.MACs[:min(len(requests.MACs), lanMACsAtOnce)]
	s.watch = requests.Watch
	s.mu.Unlock()
	var failures error
	if _, err := s.here(ctx); err != nil { // first, so that a new service learns its network
		failures = fmt.Errorf("tell the server which networks this machine is in: %w", err)
	}
	if requests.Check != nil && s.awayFrom(ctx, requests.Check.ServiceID) == nil {
		s.startCheck(ctx, *requests.Check)
	}
	for _, wake := range requests.Wakes[:min(len(requests.Wakes), lanWakesPerPull)] {
		if err := s.runWake(ctx, wake); err != nil {
			// Taken over by the fetch, so it is not sent again: the person reads why and wakes it again.
			diagnosticlog.TryWarn("a Wake-on-LAN packet could not be sent", "error", err)
			failures = errors.Join(failures, s.reportWake(ctx, wake, false, err))
			continue
		}
		s.watchWake(ctx, wake)
	}
	// Left to run out at the server: once told, it asks only for what is in reach.
	probes := slices.DeleteFunc(requests.Probes, func(probe wire.ProbeRequest) bool { return s.awayFrom(ctx, probe.ServiceID) != nil })
	failures = errors.Join(failures, s.runProbes(ctx, probes))
	if discovery := requests.Discovery; discovery != nil {
		entered := s.entered()
		items, err := s.scanOnce(ctx, discovery.Warm)
		if _, told := s.here(ctx); told != nil || s.entered() != entered {
			return false, errors.Join(failures, told, errors.New("the network changed during the scan")) // it is still asked for
		}
		report := wire.DiscoveryReport{RequestedAt: discovery.RequestedAt, Items: append([]wire.Neighbor{}, items...), Error: failureText(err)}
		failures = errors.Join(failures, s.report(ctx, func(operation string) error { return s.client.ReportLANDiscovery(ctx, operation, report) }))
	}
	return len(probes) > 0, failures
}

func (s *lanRequestService) report(ctx context.Context, send func(operation string) error) error {
	operation, err := s.operationID()
	if err != nil {
		return err
	}
	if err := send(operation); err != nil {
		return fmt.Errorf("report a LAN result: %w", err)
	}
	return nil
}

// runWake sends the magic packet toward the network holding the service's target (resolved here when a name).
func (s *lanRequestService) runWake(ctx context.Context, wake wire.WakeRequest) error {
	if err := s.awayFrom(ctx, wake.ServiceID); err != nil {
		return err
	}
	mac, err := net.ParseMAC(wake.MAC)
	if err != nil {
		return fmt.Errorf("the service's MAC address %q is not valid", wake.MAC)
	}
	target, err := s.targetAddr(ctx, wake.Target)
	if err != nil {
		return err
	}
	return s.wake(mac, target)
}

// watchWake waits for the woken device to answer and reports the outcome, without holding up other LAN work. A new
// wake of the same service replaces the one being watched.
func (s *lanRequestService) watchWake(ctx context.Context, wake wire.WakeRequest) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lanWakeWait)
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous := s.watches[wake.ServiceID]; previous != nil {
		previous()
	}
	if s.watches == nil {
		s.watches = map[string]context.CancelFunc{}
	}
	s.watches[wake.ServiceID] = cancel
	s.watching.Go(func() {
		defer safego.Report()
		defer cancel()
		up := s.untilUp(ctx, wake)
		if errors.Is(ctx.Err(), context.Canceled) {
			return // replaced by a newer wake, or shutting down
		}
		report, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		if err := s.reportWake(report, wake, up, nil); err != nil {
			diagnosticlog.TryWarn("the result of a Wake-on-LAN could not be reported", "error", err)
		}
	})
}

// untilUp checks the device every lanWakeEvery until it answers or ctx ends.
func (s *lanRequestService) untilUp(ctx context.Context, wake wire.WakeRequest) bool {
	for {
		// A check that fails says nothing about the device: the next one asks again.
		if up, err := s.up(ctx, wake.Target, wake.Ports[:min(len(wake.Ports), wire.MaxWakePorts)]); err == nil && up {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(lanWakeEvery):
		}
	}
}

func (s *lanRequestService) reportWake(ctx context.Context, wake wire.WakeRequest, up bool, sendErr error) error {
	report := wire.DiscoveryReport{Woke: &wire.WakeReport{ServiceID: wake.ServiceID, RequestedAt: wake.RequestedAt, Answered: up, Error: failureText(sendErr)}}
	return s.report(ctx, func(operation string) error { return s.client.ReportLANDiscovery(ctx, operation, report) })
}

func (s *lanRequestService) stopWatches() {
	s.mu.Lock()
	for _, cancel := range s.watches {
		cancel()
	}
	if s.checking != nil {
		s.checking.cancel()
	}
	s.mu.Unlock()
	s.watching.Wait()
}

// targetAddr is the address of a host service's target, a name resolved on this machine.
func (s *lanRequestService) targetAddr(ctx context.Context, target string) (netip.Addr, error) {
	if addr, err := netip.ParseAddr(target); err == nil {
		return addr, nil
	}
	if !nativeprivate.HostName(target) {
		return netip.Addr{}, fmt.Errorf("%w: %q is not an IP address or a host name Paperboat resolves", lanscan.ErrRefusedTarget, target)
	}
	resolveCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := s.lookup(resolveCtx, target)
	if err != nil || len(addrs) == 0 {
		return netip.Addr{}, fmt.Errorf("resolve %s on this machine to pick its network: %w", target, errors.Join(err, lanscan.ErrRefusedTarget))
	}
	return addrs[0], nil
}

// macOf is the MAC this machine's neighbour table holds for a host service's target, "" while it has none.
func (s *lanRequestService) macOf(ctx context.Context, target string) string {
	ctx, cancel := context.WithTimeout(ctx, lanMACWait)
	defer cancel()
	addr, err := s.targetAddr(ctx, target)
	if err != nil {
		return "" // the port check and the wake report a target that does not resolve
	}
	mac, err := s.neighbor(ctx, addr)
	if err != nil {
		diagnosticlog.TryWarn("a published device's MAC address could not be read", "error", err)
		return ""
	}
	return mac
}

// learnMACs reports the MAC of each published host that has none once this machine sees it: a device that was off
// when it was published is learned the first time it is on.
func (s *lanRequestService) learnMACs(ctx context.Context) {
	ticker := time.NewTicker(lanMACEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.learnPass(ctx)
		}
	}
}

func (s *lanRequestService) learnPass(ctx context.Context) {
	s.mu.Lock()
	unknown := slices.Clone(s.unknown)
	s.mu.Unlock()
	for _, request := range unknown {
		if s.awayFrom(ctx, request.ServiceID) != nil {
			continue
		}
		mac := s.macOf(ctx, request.Target)
		if mac == "" {
			continue
		}
		report := wire.DiscoveryReport{Learned: &wire.LearnedMAC{ServiceID: request.ServiceID, Target: request.Target, MAC: mac}}
		if err := s.report(ctx, func(operation string) error { return s.client.ReportLANDiscovery(ctx, operation, report) }); err != nil {
			diagnosticlog.TryWarn("a published device's MAC address could not be reported", "error", err)
			continue
		}
		s.mu.Lock()
		s.unknown = slices.DeleteFunc(s.unknown, func(other wire.MACRequest) bool { return other.ServiceID == request.ServiceID })
		s.mu.Unlock()
	}
}

// failureText is the bounded message sent to the server for a failed step ("" when it worked).
func failureText(err error) string {
	if err == nil {
		return ""
	}
	return wire.ReportText(err.Error())
}
