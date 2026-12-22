//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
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
)

// lanRequestService runs the LAN work the server queues for this machine (topic lan_requests): discovery (neighbour
// table + mDNS, optional warm), Wake-on-LAN and the common-port check of a published host. Discovery
// and check results go back on POST /v1/runtime-discoveries; a wake has no result (nothing answers a magic packet).
type lanRequestService struct {
	client      *api.Client
	operationID func() (string, error)
	events      *machineevents.Subscription
	scan        func(ctx context.Context, warm bool) ([]wire.Neighbor, error)
	probe       func(ctx context.Context, host string) ([]int, error)
	wake        func(mac net.HardwareAddr, target netip.Addr) error
	lookup      func(ctx context.Context, host string) ([]netip.Addr, error)

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func newLANRequestService(base *url.URL, transport http.RoundTripper, credentials api.MachineAuthSource, operationID func() (string, error), events *machineevents.Hub) *lanRequestService {
	// The scan itself is bounded by lanscan.MaxDuration; requests by the client timeout.
	client := api.New(base.String(), clientconfig.Credential{}, &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: rejectRuntimePolicyRedirect})
	client.SetMachineAuth(credentials)
	return &lanRequestService{client: client, operationID: operationID, events: events.Subscribe(machineevents.TopicLANRequests), scan: scanLAN, probe: lanscan.NewProber().Probe, wake: lanscan.Wake,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}, done: make(chan struct{})}
}

// scanLAN runs one scan: on a Mac paperboatd's (root) does it, because macOS shows this process no neighbours.
func scanLAN(ctx context.Context, warm bool) ([]wire.Neighbor, error) {
	if goruntime.GOOS != "darwin" || usermode.Enabled() {
		return lanscan.Scan(ctx, warm)
	}
	args, err := json.Marshal(adminapi.LANScanArgs{Warm: warm})
	if err != nil {
		return nil, err
	}
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpLANScan, Args: args})
	if err != nil {
		return nil, fmt.Errorf("scan this Mac's network: %w", err)
	}
	var found adminapi.LANScan
	if err := json.Unmarshal(response.Result, &found); err != nil {
		return nil, fmt.Errorf("read the scan of this Mac's network: %w", err)
	}
	return found.Items, nil
}

func (s *lanRequestService) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil || s.cancel != nil {
		return ErrProductionInvalid
	}
	run, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		defer safego.Report()
		defer close(s.done)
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
				diagnosticlog.TryWarn("LAN requests (discovery, wake, port check) could not be completed; retrying")
			} else {
				failures = 0
			}
			if !s.events.Wait(run, interval) {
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
			open, err := s.probe(ctx, probe.Target)
			report := wire.DiscoveryReport{Probe: &wire.ProbeReport{ServiceID: probe.ServiceID, Target: probe.Target, RequestedAt: probe.RequestedAt, OpenPorts: append([]int{}, open...), Error: failureText(err)}}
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
	var failures error
	for _, wake := range requests.Wakes[:min(len(requests.Wakes), lanWakesPerPull)] {
		if err := s.runWake(ctx, wake); err != nil {
			// Taken over by the fetch, so it is not sent again: the person wakes it again.
			diagnosticlog.TryWarn("a Wake-on-LAN packet could not be sent")
		}
	}
	failures = errors.Join(failures, s.runProbes(ctx, requests.Probes))
	if discovery := requests.Discovery; discovery != nil {
		items, err := s.scan(ctx, discovery.Warm)
		report := wire.DiscoveryReport{RequestedAt: discovery.RequestedAt, Items: append([]wire.Neighbor{}, items...), Error: failureText(err)}
		failures = errors.Join(failures, s.report(ctx, func(operation string) error { return s.client.ReportLANDiscovery(ctx, operation, report) }))
	}
	return len(requests.Probes) > 0, failures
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
	mac, err := net.ParseMAC(wake.MAC)
	if err != nil {
		return fmt.Errorf("the service's MAC address %q is not valid", wake.MAC)
	}
	target, err := netip.ParseAddr(wake.Target)
	if err != nil && !nativeprivate.HostName(wake.Target) {
		return fmt.Errorf("%w: %q is not an IP address or a host name Paperboat resolves", lanscan.ErrRefusedTarget, wake.Target)
	}
	if err != nil {
		resolveCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		addrs, lookupErr := s.lookup(resolveCtx, wake.Target)
		cancel()
		if lookupErr != nil || len(addrs) == 0 {
			return fmt.Errorf("resolve %s on this machine to pick its network: %w", wake.Target, errors.Join(lookupErr, lanscan.ErrRefusedTarget))
		}
		target = addrs[0]
	}
	return s.wake(mac, target)
}

// failureText is the bounded message sent to the server for a failed step ("" when it worked).
func failureText(err error) string {
	if err == nil {
		return ""
	}
	return wire.ReportText(err.Error())
}
