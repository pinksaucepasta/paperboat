// Package runtimeattachment connects an installed machine's loopback runtime to
// its server-authorized edge route. The edge never receives the loopback target.
package runtimeattachment

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"io"
	jitterrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	lifetimeadmission "github.com/pinksaucepasta/paperboat/shared/admission"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcastserver"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/edgeplacement"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const path = "/v1/runtime/carrier-attachment"

type Config struct {
	ControlURL             string
	StateRoot              string
	Transport              http.RoundTripper
	MachineID              string
	WorkerGeneration       uint64
	InstallationGeneration uint64
	ListenAddress          string
	// Wake makes the next poll tick run an attachment round at once: a temporary tunnel or private route changed (their
	// machine events). Without it a healthy carrier asks again only every healthyRecheck.
	Wake <-chan struct{}
	// EdgesChanged says that Paperboat's edges changed: a round follows within edgesChangedSpread.
	EdgesChanged <-chan struct{}
	// Measure asks this machine's daemon, which measures all its nodes. Without it, or when no daemon answers, the service measures itself.
	Measure func(context.Context, []netlatency.Target) ([]netlatency.Measurement, error)
	// Recorded is closed once the server has recorded this worker's first report. Until then it refuses the worker's
	// carriers, so the first round waits for it, at most recordedWait. Without it the first round runs at once.
	Recorded <-chan struct{}
}

const recordedWait = time.Second

type Service struct {
	config       Config
	auth         *machinecontrol.Source
	client       *http.Client
	sessions     *tunnellease.MachineAttachmentSessionSource
	processID    string
	broadcaster  *browserbroadcastserver.Registry
	selector     edgeplacement.Selector
	preference   *edgeplacement.Preference
	lastProbe    time.Time
	latency      []edgeLatency                       // times to send with the next control request
	relayLatency []runtimewire.RelayLatency          // the same round's times of relays
	probeDial    func(context.Context, string) error // tests only; nil dials TCP
	attached     func() int                          // tests only; nil counts the broadcaster's browsers
	endTerminals func()                              // closes the browser terminals this worker holds (OnTerminalHandover)
	mu           sync.Mutex
	cancel       context.CancelFunc
	done         chan struct{}

	// hubs are the live carriers' stream hubs, by carrier key, for endpoint routes (PLAN 3a);
	// hubsChanged is closed and replaced whenever the set changes.
	hubsMu sync.Mutex
	hubs   map[string]*tunnellease.DataCarrierLeaseHub
	// goaways tells each edge of a live carrier that it is going away (T10), keyed like hubs.
	goaways map[string]func()
	// edgeSessions is the session last attached to each edge node, so the log can say that it changed; guarded by hubsMu.
	edgeSessions map[string]attachedSession
	hubsChanged  chan struct{}
	// tunnelsServed: every edge of the attachment serves this agent's tunnels as endpoint routes
	// (PLAN 3a step 4); tunnelsChanged is closed and replaced when it changes.
	tunnelsServed  bool
	tunnelsChanged chan struct{}
	// leaving is set by the handover: no attachment round runs while the edges move to the next
	// worker, so this one cannot take its carriers back. handover runs it once (drain or Shutdown).
	leaving  atomic.Bool
	handover sync.Once
}

// Hubs are the stream hubs of the runtime carriers this agent holds
// now, and a channel closed when that set changes.
func (s *Service) Hubs() ([]*tunnellease.DataCarrierLeaseHub, <-chan struct{}) {
	s.hubsMu.Lock()
	defer s.hubsMu.Unlock()
	out := make([]*tunnellease.DataCarrierLeaseHub, 0, len(s.hubs))
	for _, hub := range s.hubs {
		out = append(out, hub)
	}
	return out, s.hubsChanged
}

func (s *Service) setHub(key string, hub *tunnellease.DataCarrierLeaseHub, goaway func()) {
	s.hubsMu.Lock()
	defer s.hubsMu.Unlock()
	if hub == nil {
		delete(s.hubs, key)
		delete(s.goaways, key)
	} else {
		s.hubs[key] = hub
		s.goaways[key] = goaway
	}
	close(s.hubsChanged)
	s.hubsChanged = make(chan struct{})
}

// OnTerminalHandover registers what ends the browser terminals this service holds once its edges have moved to the
// successor's carriers (set before Start).
func (s *Service) OnTerminalHandover(end func()) {
	s.mu.Lock()
	s.endTerminals = end
	s.mu.Unlock()
}

// BindBroadcaster connects browser output to this service's authenticated
// runtime carrier. It must be called before Start.
func (s *Service) BindBroadcaster(value *browserbroadcastserver.Registry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil || s.broadcaster != nil || value == nil {
		return errors.New("runtime broadcaster binding invalid")
	}
	s.broadcaster = value
	return nil
}

type binding struct {
	AccountID                            string `json:"account_id"`
	HostID                               string `json:"host_id"`
	TunnelID                             string `json:"tunnel_id"`
	ConnectorID                          string `json:"connector_id"`
	SessionID                            string `json:"session_id"`
	ProcessGeneration                    uint64 `json:"process_generation"`
	ConfigGeneration                     uint64 `json:"config_generation"`
	RouteID                              string `json:"route_id"`
	InstallationGeneration               uint64 `json:"installation_generation"`
	EdgeNodeID                           string `json:"edge_node_id"`
	EdgeProcessEpoch                     string `json:"edge_process_epoch"`
	EdgeCarrierServerSPKISHA256          string `json:"edge_carrier_server_spki_sha256"`
	EdgeCarrierServerCertificateChainPEM string `json:"edge_carrier_server_certificate_chain_pem"`
	MachineIdentityPublicKey             string `json:"machine_identity_public_key"`
	MachineIdentityThumbprint            string `json:"machine_identity_thumbprint"`
}
type admission struct {
	Schema         string                    `json:"schema"`
	Binding        binding                   `json:"binding"`
	EdgeEndpoints  []string                  `json:"edge_endpoints"`
	EdgeAddress    string                    `json:"edge_address,omitempty"`
	Hostname       string                    `json:"hostname"`
	RouteKind      string                    `json:"route_kind"`
	ExpiresAt      time.Time                 `json:"expires_at"`
	EdgeCandidates []edgeplacement.Candidate `json:"edge_candidates"`
	Backup         *admissionBinding         `json:"backup,omitempty"`
	// More are the carriers after the backup; TerminalEdgeNodeIDs the edges whose carriers may carry browser
	// terminals (Paperboat's managed edges). Absent means every carrier may, empty none.
	More                   []admissionBinding `json:"more,omitempty"`
	TerminalEdgeNodeIDs    []string           `json:"terminal_edge_node_ids"`
	ActiveEdgeNodeID       string             `json:"active_edge_node_id,omitempty"`
	ActiveEdgeProcessEpoch string             `json:"active_edge_process_epoch,omitempty"`
	TunnelEndpointsServed  bool               `json:"tunnel_endpoints_served,omitempty"`
}

type admissionBinding struct {
	Schema        string    `json:"schema"`
	Binding       binding   `json:"binding"`
	EdgeEndpoints []string  `json:"edge_endpoints"`
	EdgeAddress   string    `json:"edge_address,omitempty"`
	Hostname      string    `json:"hostname"`
	RouteKind     string    `json:"route_kind"`
	ExpiresAt     time.Time `json:"expires_at"`
}
type live struct {
	key     string
	route   string
	active  *connector.ActiveDataCarrier
	hub     *tunnellease.DataCarrierLeaseHub
	streams *tunnelmanager.RunningOriginStreams
	release func(context.Context) error
	open    browserbroadcastserver.OpenPublisher
}

// attachmentCheckTimeout bounds one attachment reconciliation: the control
// request, an edge probe and any follow-up request.
const attachmentCheckTimeout = 10 * time.Second

// revocationConfirmation is how long the control plane must keep refusing this machine (401, 403, 404) before the
// attachment treats it as revoked and ends for good. A server swap or rollback answers a valid machine with a refusal
// for a while (2026-11-12: canary-b's attachment ended at the first 401 of a rollback and never came back while the
// daemon kept running). Tailscale also acts only on the server's explicit key-expired report, not on a refused request
// (~/ref/tailscale/control/controlclient/direct.go:870).
var revocationConfirmation = 2 * time.Minute

// refusedAttachment is a control-plane refusal that may mean revoked; run ends the attachment only when the
// refusals last revocationConfirmation.
type refusedAttachment struct{ cause error }

func (e *refusedAttachment) Error() string { return e.cause.Error() }
func (e *refusedAttachment) Unwrap() error { return e.cause }

// Is makes the admission poll recheck a refusal after its tick, not after the backoff an earlier outage built up.
func (e *refusedAttachment) Is(target error) bool {
	return target == lifetimeadmission.ErrRevocationPending
}

type retryState struct {
	attempts int
	next     time.Time
	nodeID   string
	epoch    string
}

func New(config Config) (*Service, error) {
	u, err := url.Parse(config.ControlURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || config.StateRoot == "" || config.MachineID == "" || config.WorkerGeneration == 0 || config.InstallationGeneration == 0 || config.ListenAddress == "" {
		return nil, errors.New("invalid runtime attachment configuration")
	}
	host, portText, err := net.SplitHostPort(config.ListenAddress)
	port, portErr := strconv.Atoi(portText)
	if err != nil || portErr != nil || port < 1024 || port > 65535 || (host != "127.0.0.1" && host != "::1") {
		return nil, errors.New("runtime attachment requires loopback listener")
	}
	auth, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: config.ControlURL, StateRoot: config.StateRoot, Transport: config.Transport})
	if err != nil {
		return nil, err
	}
	carrierConfig := connector.DefaultDataCarrierPoolConfig()
	// Runtime attachments share one edge carrier; capacity comes from its
	// streams, not from opening a carrier for each browser participant.
	carrierConfig.MaximumCarriers = 1
	sessions, err := tunnellease.NewMachineAttachmentSessionSource(tunnellease.MachineAttachmentSessionSourceConfig{StateRoot: config.StateRoot, Carrier: carrierConfig})
	if err != nil {
		return nil, err
	}
	processID, err := randomID("process")
	if err != nil {
		return nil, err
	}
	return &Service{hubs: map[string]*tunnellease.DataCarrierLeaseHub{}, goaways: map[string]func(){}, hubsChanged: make(chan struct{}), tunnelsChanged: make(chan struct{}), config: config, auth: auth, client: &http.Client{Transport: config.Transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("runtime attachment redirect refused") }}, sessions: sessions, processID: processID}, nil
}

func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		return errors.New("runtime attachment start context required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !supportref.Valid(supportref.FromContext(ctx)) {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		return errors.New("runtime attachment already started")
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	go func() { defer safego.Report(); defer close(s.done); s.run(runCtx) }()
	return nil
}

// handOver is make-before-break, as cloudflared unregisters a connection and serves on for its
// grace period (connection/control.go waitForUnregister): each edge hears that its carrier is going
// away and sends new requests to the next worker's carrier once that one has attached there; until
// then this one keeps serving.
func (s *Service) handOver(ctx context.Context) {
	s.handover.Do(func() {
		s.leaving.Store(true)
		s.sendGoaways()
		now := time.Now()
		s.awaitHandover(ctx, now, now)
	})
}

// DrainBrowserTerminals is a retiring worker's drain (pb update), as nginx's graceful shutdown keeps an old
// worker's open connections (ngx_process_cycle.c) and cloudflared serves in-flight streams after it
// unregisters (connection/control.go:124 waitForUnregister): after the handover the edges send new
// requests and terminals to the next worker, and this one keeps its carriers for what it already
// serves: the browser terminals it holds and every open stream (a temporary tunnel's websocket or request),
// until the last one ends, runtimewire.DrainLimit, or ctx. Shutdown then closes the carriers; it
// cancelled the route forwarders and closed the pools at once, which cut a temporary tunnel websocket on
// every worker replacement (websocket close 1006, prod canary 12-05..12-11). A revocation ends a
// drained terminal at the edge at once. The name stays: Host finds it by interface assertion.
func (s *Service) DrainBrowserTerminals(ctx context.Context) error {
	s.handOver(ctx)
	// The edges now send to the successor. A browser still on this worker is not served any more by a retiring
	// generation: end it, and the edge moves it at once instead of leaving it attached to silence.
	s.mu.Lock()
	end := s.endTerminals
	done := s.done
	s.mu.Unlock()
	if end != nil {
		end()
	}
	attached := s.attached
	if attached == nil && s.broadcaster != nil {
		attached = s.broadcaster.Attached
	}
	if attached == nil {
		attached = func() int { return 0 }
	}
	limit := time.NewTimer(terminalDrainLimit)
	defer limit.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for attached() != 0 || s.openStreams() != 0 {
		select {
		case <-done: // nil before Start: never ready
			return nil
		case <-limit.C:
			// What is still open is closed by Shutdown; each carrier logs the reason first.
			hubs, _ := s.Hubs()
			for _, hub := range hubs {
				hub.Carrier().LogEvent(connector.CarrierEvent{Event: "drain", Reason: "drain_limit"})
			}
			diagnosticlog.TryInfo("retiring worker drain reached its limit; its open streams close, the edge moves browser terminals to the next worker", "attached", attached(), "open_streams", s.openStreams())
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

// openStreams is how many streams this worker's carriers still carry. Hubs may share a carrier: the
// sum is only compared with zero.
func (s *Service) openStreams() int {
	hubs, _ := s.Hubs()
	total := 0
	for _, hub := range hubs {
		total += hub.Carrier().ActiveStreams()
	}
	return total
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.handOver(ctx)
	// An earlier drain (browser terminals) may have ended while an edge still holds a route only on this
	// worker's carrier (a test VM vm1-1a6479a4-124638, the tunnel route for 7 s): serve until it stops sending.
	s.awaitHandover(ctx, time.Now(), time.Time{})
	// Canceling closes the carriers.
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	done := s.done
	s.mu.Unlock()
	if done == nil {
		return s.sessions.Close(ctx)
	}
	select {
	case <-done:
		return s.sessions.Close(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) run(ctx context.Context) {
	lifetime, err := lifetimeadmission.Admit(ctx, time.Time{}, nil)
	if err != nil {
		return
	}
	defer lifetime.Close()
	ctx = lifetime.Context()
	lives := map[string]*live{}
	retries := map[string]retryState{}
	publisherKey := ""
	// noTerminalEdge: the server named no edge that may carry terminals (a self-hosted-only workspace with no managed
	// edge ready), so no carrier publishes and none is expected to.
	noTerminalEdge := false
	var lastFailure *failureClass
	var pacer roundPacer
	var refusedSince time.Time
	defer func() {
		var cleanupErr error
		if s.broadcaster != nil {
			s.broadcaster.SetPublisher(nil)
		}
		for _, item := range lives {
			cleanupErr = errors.Join(cleanupErr, s.closeLive(item, "service_stopping"))
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cleanupErr = errors.Join(cleanupErr, s.sessions.Close(cleanup))
		if cleanupErr != nil {
			failure := cleanupFailure(cleanupErr)
			fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "tunnel_attachment", "lifecycle", "service_failed", failure)
			if fault.Outcome != "canceled" {
				errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "tunnel_attachment", "lifecycle", "service_failed", failure)
			}
		}
	}()
	if s.config.Recorded != nil {
		limit := time.NewTimer(recordedWait)
		select {
		case <-s.config.Recorded:
		case <-limit.C:
		case <-ctx.Done():
		}
		limit.Stop()
	}
	stopPoll := lifetime.Poll(func(context.Context) error {
		// Poll bounds its own context to the 1s revocation cadence. That is far
		// too short for a control round trip plus an edge probe, and an
		// unresponsive candidate would then fail the whole check on every poll
		// and keep the carrier from ever connecting. Each attachment check owns
		// a bounded context derived from the service lifetime instead.
		select {
		case <-s.config.Wake:
			pacer.wake()
		default:
		}
		select {
		case <-s.config.EdgesChanged:
			pacer.within(time.Now(), edgesChangedSpread)
		default:
		}
		if s.leaving.Load() || !pacer.due(time.Now(), carrierLost(lives, publisherKey)) {
			return nil
		}
		checkCtx, cancelCheck := context.WithTimeout(ctx, attachmentCheckTimeout)
		defer cancelCheck()
		var wanted map[string]bool // the carriers the server lists
		response, err := s.fetch(checkCtx, "", "")
		var probeErr error
		if err == nil && len(response.EdgeCandidates) != 0 && (s.lastProbe.IsZero() || time.Since(s.lastProbe) >= 30*time.Second) {
			first := s.lastProbe.IsZero()
			measurements, probeFailure := s.measure(checkCtx, response.EdgeCandidates)
			s.lastProbe = time.Now()
			if probeFailure != nil {
				// Placement is an optimization: connect with the server's own
				// ordering and report the probe failure afterwards.
				probeErr = peerConnectFailure(probeFailure)
			} else {
				eligible := measurements[:0]
				for _, measurement := range measurements {
					failed := measurement.Candidate.MeasureOnly
					for _, retry := range retries {
						if retry.nodeID == measurement.Candidate.NodeID && retry.epoch == measurement.Candidate.ProcessEpoch && time.Now().Before(retry.next) {
							failed = true
							break
						}
					}
					if !failed {
						eligible = append(eligible, measurement)
					}
				}
				measurements = eligible
			}
			// The first times are reported before a carrier is opened: the server places a new workspace by them.
			report := first && len(s.latency) != 0
			if probeErr == nil && len(measurements) != 0 {
				selected, selectErr := s.selector.Select(s.lastProbe, measurements)
				if selectErr != nil {
					err = classifyFailure(selectErr, "reconciliation", "service_failed")
				} else if s.preference == nil || *s.preference != selected {
					s.preference, report = &selected, true
				}
			}
			if err == nil && report {
				response, err = s.fetch(checkCtx, "", "")
			}
		}
		answered := err == nil
		var retryAt time.Time // when the first carrier that did not connect may be dialed again
		if answered {
			s.hubsMu.Lock()
			if s.tunnelsServed != response.TunnelEndpointsServed {
				s.tunnelsServed = response.TunnelEndpointsServed
				close(s.tunnelsChanged)
				s.tunnelsChanged = make(chan struct{})
			}
			s.hubsMu.Unlock()
			ordered := response.carriers()
			noTerminalEdge = response.TerminalEdgeNodeIDs != nil && len(response.TerminalEdgeNodeIDs) == 0
			wanted = make(map[string]bool, len(ordered))
			for _, admission := range ordered {
				key := carrierKey(admission)
				wanted[key] = true
			}
			for key, item := range lives {
				if carrierRetired(item.active.Pool().State() == connector.DataCarrierPoolReady, wanted[key], len(lives)) {
					diagnosticlog.TryInfo("runtime carrier retired", "wanted", wanted[key], "pool_state", string(item.active.Pool().State()))
					if publisherKey == key {
						publisherKey = ""
					}
					reason := "unwanted"
					if item.active.Pool().State() != connector.DataCarrierPoolReady {
						reason = "pool_not_ready"
					}
					if closeErr := s.closeLive(item, reason); closeErr != nil {
						err = errors.Join(err, cleanupFailure(closeErr))
					}
					delete(lives, key)
				}
			}
			for _, admission := range ordered {
				key := carrierKey(admission)
				if item := lives[key]; item != nil {
					continue
				}
				if retry := retries[key]; time.Now().Before(retry.next) {
					continue
				}
				item, connectErr := s.connect(ctx, admission, key, response.terminalCapable(admission.Binding.EdgeNodeID))
				if connectErr != nil {
					err = connectErr
					s.lastProbe = time.Time{}
					retry := retries[key]
					retry.nodeID, retry.epoch = admission.Binding.EdgeNodeID, admission.Binding.EdgeProcessEpoch
					if retry.attempts < 4 {
						retry.attempts++
					}
					delay := time.Duration(1<<retry.attempts)*time.Second + time.Duration(jitterrand.Int64N(int64(time.Second)))
					retry.next = time.Now().Add(delay)
					retries[key] = retry
					continue
				}
				delete(retries, key)
				lives[key] = item
				// Each terminal carrier publishes the output of the browsers that reach the machine through it.
				if s.broadcaster != nil && item.open != nil {
					s.broadcaster.SetCarrier(key, item.open)
				}
			}
			for key, retry := range retries {
				if !wanted[key] {
					delete(retries, key)
				} else if lives[key] == nil && (retryAt.IsZero() || retry.next.Before(retryAt)) {
					retryAt = retry.next
				}
			}
			chosen, chosenAdmission := chooseLive(ordered, lives, response.ActiveEdgeNodeID, response.ActiveEdgeProcessEpoch)
			if chosen != nil && (response.ActiveEdgeNodeID != chosenAdmission.Binding.EdgeNodeID || response.ActiveEdgeProcessEpoch != chosenAdmission.Binding.EdgeProcessEpoch) {
				updated, updateErr := s.fetch(checkCtx, chosenAdmission.Binding.EdgeNodeID, chosenAdmission.Binding.EdgeProcessEpoch)
				if updateErr == nil {
					response = updated
				} else {
					err, answered = updateErr, false
				}
			}
			if chosen == nil || response.ActiveEdgeNodeID != chosenAdmission.Binding.EdgeNodeID || response.ActiveEdgeProcessEpoch != chosenAdmission.Binding.EdgeProcessEpoch {
				chosen = nil
				for _, candidate := range ordered {
					if candidate.Binding.EdgeNodeID == response.ActiveEdgeNodeID && candidate.Binding.EdgeProcessEpoch == response.ActiveEdgeProcessEpoch {
						chosen, chosenAdmission = lives[carrierKey(candidate)], candidate
						break
					}
				}
			}
			// publisherKey is the active edge's carrier, the one readiness waits for. A carrier that cannot carry
			// terminals (a customer-run edge) is never it.
			if chosen == nil || chosen.open == nil || response.ActiveEdgeNodeID != chosenAdmission.Binding.EdgeNodeID || response.ActiveEdgeProcessEpoch != chosenAdmission.Binding.EdgeProcessEpoch {
				publisherKey = ""
			} else {
				publisherKey = chosen.key
			}
		}
		if err == nil && probeErr != nil {
			err = probeErr
		}
		for key, item := range lives {
			if item.active.Pool().State() == connector.DataCarrierPoolReady {
				continue
			}
			diagnosticlog.TryInfo("runtime carrier closed: its pool is not ready", "pool_state", string(item.active.Pool().State()))
			if publisherKey == key {
				publisherKey = ""
			}
			if closeErr := s.closeLive(item, "pool_not_ready"); closeErr != nil {
				err = errors.Join(err, cleanupFailure(closeErr))
			}
			delete(lives, key)
		}
		expiresAt := response.ExpiresAt
		for _, other := range response.carriers() {
			if other.ExpiresAt.Before(expiresAt) {
				expiresAt = other.ExpiresAt
			}
		}
		var refused *refusedAttachment
		switch {
		case errors.As(err, &refused):
			if refusedSince.IsZero() {
				refusedSince = time.Now()
			}
			if time.Since(refusedSince) >= revocationConfirmation {
				err = errors.Join(lifetimeadmission.ErrRevoked, err)
			}
		case err == nil:
			refusedSince = time.Time{}
		}
		switch now := time.Now(); {
		case err == nil && len(lives) <= maxHeldCarriers && holdsAll(lives, wanted) && carriersReady(lives, publisherKey, noTerminalEdge):
			pacer.healthy(now, now.Add(serverclock.Until(expiresAt)))
		case !answered || anyDraining(lives): // a draining edge's replacement may be listed any second
			pacer.unhealthy(time.Time{})
		case !retryAt.IsZero():
			pacer.unhealthy(retryAt)
		case err != nil:
			pacer.unhealthy(time.Time{})
		default:
			pacer.settling(now)
		}
		if err != nil {
			s.lastProbe = time.Time{}
			lastFailure = s.observeFailure(ctx, err, lastFailure)
		} else if lastFailure != nil {
			errorreport.Current().Lifecycle(ctx, "edge", "tunnel_attachment", "recovered", "success")
			lastFailure = nil
		}
		return err
	})
	defer stopPoll()
	<-ctx.Done()
}

// holdsAll reports whether every listed carrier is up. One the server no longer lists (its edge finishes the open streams
// after a move) is not waited for: counted, it kept a healthy machine asking every few seconds until the drain ended.
func holdsAll(lives map[string]*live, wanted map[string]bool) bool {
	for key := range wanted {
		if lives[key] == nil {
			return false
		}
	}
	return len(wanted) != 0
}

// carriersReady reports whether every connected carrier is ready and one of them publishes from a
// carrier its edge is not draining (a goaway with no replacement yet runs a round, which moves
// the publisher and the active edge to the other carrier). With no terminal-capable edge there is no publisher to
// wait for: terminals are unavailable, everything else is healthy.
func carriersReady(lives map[string]*live, publisherKey string, noTerminalEdge bool) bool {
	if len(lives) == 0 || !noTerminalEdge && (publisherKey == "" || lives[publisherKey] == nil || lives[publisherKey].edgeDraining()) {
		return false
	}
	for _, item := range lives {
		if item.active.Pool().State() != connector.DataCarrierPoolReady {
			return false
		}
	}
	return true
}

// carrierLost reports whether a carrier ended since the last round, which leaves only ready ones, or the publisher's edge
// said it is going away.
func carrierLost(lives map[string]*live, publisherKey string) bool {
	for _, item := range lives {
		if item.active.Pool().State() != connector.DataCarrierPoolReady {
			return true
		}
	}
	return lives[publisherKey] != nil && lives[publisherKey].edgeDraining()
}

func anyDraining(lives map[string]*live) bool {
	for _, item := range lives {
		if item.edgeDraining() {
			return true
		}
	}
	return false
}

// maxHeldCarriers is the admitted carriers: every ready node of the pair's two regions, and up to two managed terminal edges (two managed regions) next to a self-hosted pair. A ready carrier the server no longer lists stays up while the pair has room; the edge ends it when its admission leaves the pull snapshot (a node past its drain deadline).
const maxHeldCarriers = runtimewire.MaximumCarriers

// carrierRetired reports whether a live carrier is closed. The server stops listing an edge whose control heartbeat
// went stale (30 s), which is also what a control outage between that edge and the server looks like, while the
// carrier to it is healthy and the edge keeps serving from its last decisions (F21-17; cloudflared keeps its tunnel
// connections without the API). A ready carrier therefore ends only when its pool fails, the edge sends goaway, or
// more than the pair is held.
func carrierRetired(ready, wanted bool, held int) bool {
	return !ready || !wanted && held > maxHeldCarriers
}

func chooseLive(ordered []admissionBinding, lives map[string]*live, activeNode, activeEpoch string) (*live, admissionBinding) {
	// Preserve the confirmed active carrier while it remains in the measured
	// pair. A recovered faster edge becomes a ready backup; moving the public
	// route immediately can strand browsers on their cached DNS address. A
	// carrier whose edge is draining (goaway, no replacement yet) is chosen only
	// when no other is live.
	for _, draining := range []bool{false, true} {
		usable := func(item *live) bool { return item != nil && (draining || !item.edgeDraining()) }
		for _, candidate := range ordered {
			if candidate.Binding.EdgeNodeID == activeNode && candidate.Binding.EdgeProcessEpoch == activeEpoch {
				if item := lives[carrierKey(candidate)]; usable(item) {
					return item, candidate
				}
				break
			}
		}
		for _, candidate := range ordered {
			if item := lives[carrierKey(candidate)]; usable(item) {
				return item, candidate
			}
		}
	}
	return nil, admissionBinding{}
}

// edgeDraining: every carrier of this live's pool is draining (its edge said it is going away).
func (l *live) edgeDraining() bool {
	return l.active != nil && l.active.Pool().EdgeDraining()
}

type failureClass struct {
	stage, code, cause string
	errno, status      int
}

func (s *Service) observeFailure(ctx context.Context, err error, previous *failureClass) *failureClass {
	fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "tunnel_attachment", "lifecycle", "service_failed", err)
	if fault.Outcome == "canceled" {
		return previous
	}
	class := failureClass{stage: fault.Stage, code: fault.Code, cause: fault.Cause, errno: fault.Errno, status: fault.HTTPStatus}
	if previous != nil && *previous == class {
		return previous
	}
	if !errorreport.HTTPAttemptObserved(err) {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "tunnel_attachment", "lifecycle", "service_failed", err)
	}
	return &class
}

func (s *Service) fetch(ctx context.Context, activeNode, activeEpoch string) (out admission, returnErr error) {
	op, err := randomID("operation")
	if err != nil {
		return out, controlFailure(err)
	}
	_, portText, _ := net.SplitHostPort(s.config.ListenAddress)
	port, _ := strconv.Atoi(portText) // validated by New
	request := map[string]any{"operation_id": op, "process_id": s.processID, "worker_generation": s.config.WorkerGeneration, "installation_generation": s.config.InstallationGeneration, "runtime_listen_port": port, "capabilities": []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}}
	if s.preference != nil {
		request["edge_preference"] = s.preference
	}
	// The server shows these to the person; one report per round is enough.
	if len(s.latency) != 0 {
		request["edge_latency"], s.latency = s.latency, nil
	}
	if len(s.relayLatency) != 0 {
		request["relay_latency"], s.relayLatency = s.relayLatency, nil
	}
	if activeNode != "" {
		request["active_edge_node_id"], request["active_edge_process_epoch"] = activeNode, activeEpoch
	}
	res, err := s.post(ctx, path, op, request)
	if err != nil {
		return out, err
	}
	defer func() {
		if closeErr := res.Body.Close(); closeErr != nil {
			out = admission{}
			if returnErr != nil {
				closeErr = errors.Join(returnErr, closeErr)
			}
			returnErr = controlFailure(closeErr)
		}
	}()
	if res.StatusCode != http.StatusOK {
		_, drainErr := io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		statusErr := errorreport.HTTPStatusFailure(res)
		if drainErr != nil {
			statusErr = errors.Join(statusErr, drainErr)
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound {
			statusErr = &refusedAttachment{cause: statusErr}
		}
		return out, controlFailure(statusErr)
	}
	var envelope struct {
		Data admission `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&envelope); err != nil {
		return out, controlFailure(errors.Join(tunnellease.ErrMachineAttachmentSessionInvalid, err))
	}
	out = envelope.Data
	if out.Schema != "paperboat.runtime-carrier/v1" || out.Binding.HostID != s.config.MachineID || out.Binding.InstallationGeneration != s.config.InstallationGeneration || out.Binding.ProcessGeneration != s.config.WorkerGeneration || out.Binding.RouteID == "" || out.Binding.SessionID == "" || out.RouteKind != "runtime_https_wss" || !out.ExpiresAt.After(serverclock.Now()) {
		return admission{}, controlFailure(tunnellease.ErrMachineAttachmentSessionInvalid)
	}
	for _, other := range out.carriers()[1:] {
		if other.Schema != out.Schema || other.Binding.HostID != out.Binding.HostID || other.Binding.AccountID != out.Binding.AccountID || other.Binding.RouteID != out.Binding.RouteID || other.Binding.EdgeNodeID == out.Binding.EdgeNodeID || other.Binding.EdgeProcessEpoch == "" || other.Binding.InstallationGeneration != out.Binding.InstallationGeneration || other.Binding.ProcessGeneration != out.Binding.ProcessGeneration || other.RouteKind != out.RouteKind || !other.ExpiresAt.After(serverclock.Now()) {
			return admission{}, controlFailure(tunnellease.ErrMachineAttachmentSessionInvalid)
		}
	}
	return out, nil
}

// post sends one machine-signed control request.
func (s *Service) post(ctx context.Context, endpointPath, op string, request any) (*http.Response, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, controlFailure(err)
	}
	token, err := s.auth.Token(ctx)
	if err != nil {
		// A long-idle installation may have missed the renewal window. Its
		// enrolled machine identity can recover the control credential.
		token, err = s.auth.EnsureInitial(ctx)
		if err != nil {
			return nil, controlFailure(err)
		}
	}
	proof, err := s.auth.Proof(ctx, op, http.MethodPost, endpointPath, body)
	if err != nil {
		return nil, controlFailure(err)
	}
	endpoint := strings.TrimRight(s.config.ControlURL, "/") + endpointPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, controlFailure(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Paperboat-Machine-Identity", token)
	req.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, controlFailure(err)
	}
	return res, nil
}

func (a admission) primary() admissionBinding {
	return admissionBinding{Schema: a.Schema, Binding: a.Binding, EdgeEndpoints: a.EdgeEndpoints, EdgeAddress: a.EdgeAddress, Hostname: a.Hostname, RouteKind: a.RouteKind, ExpiresAt: a.ExpiresAt}
}

// carriers is every carrier the server admitted: the primary, the backup, then the rest.
func (a admission) carriers() []admissionBinding {
	out := []admissionBinding{a.primary()}
	if a.Backup != nil {
		out = append(out, *a.Backup)
	}
	return append(out, a.More...)
}

// terminalCapable reports whether browser terminals may use the carrier to this edge: only Paperboat's managed
// edges, never a customer-run one. An answer without the list (nil) allows every carrier; an empty list allows none.
func (a admission) terminalCapable(edgeNodeID string) bool {
	return a.TerminalEdgeNodeIDs == nil || slices.Contains(a.TerminalEdgeNodeIDs, edgeNodeID)
}

func carrierKey(a admissionBinding) string {
	return a.Binding.SessionID + "/" + a.Binding.EdgeProcessEpoch + "/" + a.Binding.RouteID
}

func (s *Service) connect(ctx context.Context, a admissionBinding, key string, terminal bool) (*live, error) {
	b := a.Binding
	carrier, err := s.sessions.AcquireRuntimeCarrier(ctx, tunnellease.RuntimeCarrierAdmission{AccountID: b.AccountID, MachineID: b.HostID, MachineIdentityPublicKey: b.MachineIdentityPublicKey, MachineIdentityThumbprint: b.MachineIdentityThumbprint, TunnelID: b.TunnelID, ConnectorID: b.ConnectorID, SessionID: b.SessionID, ProcessGeneration: b.ProcessGeneration, ConfigGeneration: b.ConfigGeneration, EdgeNodeID: b.EdgeNodeID, EdgeProcessEpoch: b.EdgeProcessEpoch, EdgeCarrierServerSPKISHA256: b.EdgeCarrierServerSPKISHA256, EdgeCarrierServerCertificateChainPEM: b.EdgeCarrierServerCertificateChainPEM, EdgeEndpoints: a.EdgeEndpoints, EdgeAddress: a.EdgeAddress, ExpiresAt: a.ExpiresAt})
	if err != nil {
		return nil, carrierFailure(err)
	}
	// One hub owns the carrier's inbound streams and routes them by route id: the runtime route
	// to the origin forwarder, endpoint routes (temporary tunnels) to their route carriers.
	// A stream the hub refuses (a route not registered on it) is logged: a silent refusal hid that a new worker
	// served none of its engine tunnels (prod 2026-11-17).
	observe := func(err error) {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "runtime_attachment", "stream_open", "transport_failed", err)
	}
	hub, err := tunnellease.NewDataCarrierLeaseHub(ctx, tunnellease.DataCarrierLeaseHubConfig{Active: carrier.Active, Identity: carrier.Identity, EdgeNodeID: b.EdgeNodeID, EdgeProcessEpoch: b.EdgeProcessEpoch, ObserveStreamError: observe})
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return nil, streamOpenFailure(errors.Join(err, carrier.Release(cleanup)))
	}
	// Browser terminals (and the rest of the runtime route) are served on Paperboat's managed edges only: a carrier to
	// a customer-run edge gets no runtime route and no terminal output stream, so that edge cannot reach them.
	var streams *tunnelmanager.RunningOriginStreams
	var opener browserbroadcastserver.OpenPublisher
	if terminal {
		registration, registerErr := hub.Register(b.RouteID)
		if registerErr != nil {
			_ = hub.Close()
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return nil, streamOpenFailure(errors.Join(registerErr, carrier.Release(cleanup)))
		}
		forwarder := runtimeOriginForwarder(key)
		route := hoststate.TunnelConfigRoute{ID: b.RouteID, Protocol: "http", MatchType: "exact", MatchHostname: a.Hostname, OriginScheme: "http", OriginAddress: s.config.ListenAddress, PreserveHost: true, TLSVerification: "not_applicable", ConnectTimeoutMs: 5000, IdleTimeoutMs: 3600000, MaxConcurrentStreams: 256, DesiredState: "active"}
		var startErr error
		streams, startErr = forwarder.StartFrom(ctx, registration, carrier.Identity, []hoststate.TunnelConfigRoute{route})
		if startErr != nil {
			_ = hub.Close()
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			releaseErr := carrier.Release(cleanup)
			return nil, streamOpenFailure(errors.Join(startErr, releaseErr))
		}
		opener = browserbroadcastserver.OpenPublisher(func(openCtx context.Context, terminalSessionID string) (io.WriteCloser, error) {
			if err := openCtx.Err(); err != nil {
				return nil, err
			}
			return carrier.Active.OpenStream(openCtx, connector.StreamOpen{
				Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: b.AccountID,
				TunnelID: b.TunnelID, ConnectorID: b.ConnectorID, SessionID: b.SessionID,
				ProcessGeneration: b.ProcessGeneration, Generation: b.ConfigGeneration,
				RouteID: b.RouteID, RequestID: terminalSessionID, Kind: "browser_terminal_output",
			})
		})
	}
	goaway := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		requestID, err := randomID("request")
		if err != nil {
			return
		}
		stream, err := carrier.Active.OpenStream(ctx, connector.StreamOpen{
			Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: b.AccountID,
			TunnelID: b.TunnelID, ConnectorID: b.ConnectorID, SessionID: b.SessionID,
			ProcessGeneration: b.ProcessGeneration, Generation: b.ConfigGeneration,
			RouteID: b.RouteID, RequestID: requestID, Kind: connectorprotocol.Goaway,
		})
		if err != nil {
			return
		}
		defer stream.Close()
		carrier.Active.LogEvent(connector.CarrierEvent{Event: "drain", Route: b.RouteID, Reason: "host_goaway"})
		if connectorprotocol.WriteGoawayNotice(stream, connectorprotocol.GoawayHostDraining, time.Now().Add(carrierDrainGrace)) != nil {
			return
		}
		// The edge closes the stream once it has the notice; wait for that (bounded by ctx) so the
		// carrier is not torn down first.
		received := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, io.LimitReader(stream, 1)); close(received) }()
		select {
		case <-received:
		case <-ctx.Done():
		}
	}
	s.setHub(key, hub, goaway)
	s.logAttach(carrier.Active, b)
	return &live{key: key, route: b.RouteID, active: carrier.Active, hub: hub, streams: streams, release: carrier.Release, open: opener}, nil
}

// runtimeOriginForwarder serves the machine's own runtime listener over the carrier. The control
// plane's requests to it (inbox listing, read and delete) carry X-Paperboat-* headers that the
// forwarder would strip for a user's origin.
func runtimeOriginForwarder(carrier string) tunnelmanager.OriginStreamForwarder {
	stamp := http.Header{}
	stamp.Set(browserbroadcastserver.CarrierHeader, carrier)
	return tunnelmanager.OriginStreamForwarder{Transport: &tunnelmanager.OriginHTTPTransport{KeepControlPlaneHeaders: true, Stamp: stamp}}
}

// sendGoaways tells every edge of a live carrier, in parallel, that it is going away.
func (s *Service) sendGoaways() {
	s.hubsMu.Lock()
	goaways := make([]func(), 0, len(s.goaways))
	for _, goaway := range s.goaways {
		goaways = append(goaways, goaway)
	}
	s.hubsMu.Unlock()
	var sent sync.WaitGroup
	for _, goaway := range goaways {
		sent.Go(goaway)
	}
	sent.Wait()
}

// carrierDrainGrace is how long a closing carrier keeps serving after its goaway (the edges move
// to the next worker's carrier within it) and how long its open streams may then finish.
const carrierDrainGrace = 10 * time.Second

// terminalDrainLimit is runtimewire.DrainLimit; a variable for tests.
var terminalDrainLimit = runtimewire.DrainLimit

// handoverQuiet: once the edges have opened no stream on this worker's carriers for this long
// after the goaway, they have moved to the next worker's carriers (an edge pulls a changed
// endpoint admission within a second) and this worker may close.
const handoverQuiet = 2 * time.Second

// awaitHandover waits until no edge opened a stream on a live carrier for handoverQuiet, counted from the
// later of quietSince and the last stream, at most carrierDrainGrace after start.
func (s *Service) awaitHandover(ctx context.Context, start, quietSince time.Time) {
	deadline := start.Add(carrierDrainGrace)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		hubs, _ := s.Hubs()
		last := quietSince
		for _, hub := range hubs {
			if at := hub.LastStream(); at.After(last) {
				last = at
			}
		}
		now := time.Now()
		if len(hubs) == 0 || now.Sub(last) >= handoverQuiet || !now.Before(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// attachedSession is what an edge node's carrier was admitted under.
type attachedSession struct {
	sessionID, edgeEpoch                string
	processGeneration, configGeneration uint64
}

// maximumTrackedEdges bounds edgeSessions; far above any placement's edge nodes.
const maximumTrackedEdges = 64

// logAttach writes the carrier log's attach line, after a session_change line when the edge node's carrier now runs
// under another session, edge process or generation than the one before.
func (s *Service) logAttach(active *connector.ActiveDataCarrier, b binding) {
	next := attachedSession{sessionID: b.SessionID, edgeEpoch: b.EdgeProcessEpoch, processGeneration: b.ProcessGeneration, configGeneration: b.ConfigGeneration}
	s.hubsMu.Lock()
	previous, known := s.edgeSessions[b.EdgeNodeID]
	if s.edgeSessions == nil || len(s.edgeSessions) >= maximumTrackedEdges {
		s.edgeSessions = make(map[string]attachedSession)
	}
	s.edgeSessions[b.EdgeNodeID] = next
	s.hubsMu.Unlock()
	if known && previous != next {
		reason := "config_generation"
		switch {
		case previous.sessionID != next.sessionID:
			reason = "session"
		case previous.edgeEpoch != next.edgeEpoch:
			reason = "edge_process_epoch"
		case previous.processGeneration != next.processGeneration:
			reason = "process_generation"
		}
		active.LogEvent(connector.CarrierEvent{Event: "session_change", Route: b.RouteID, Reason: reason, PreviousSessionID: previous.sessionID})
	}
	active.LogEvent(connector.CarrierEvent{Event: "attach", Route: b.RouteID})
}

// closeLive retires one attached carrier; reason goes to the carrier log.
func (s *Service) closeLive(l *live, reason string) error {
	if l == nil {
		return nil
	}
	if s.broadcaster != nil {
		s.broadcaster.SetCarrier(l.key, nil) // its browsers reconnect; other carriers keep publishing
	}
	l.active.LogEvent(connector.CarrierEvent{Event: "detach", Route: l.route, Reason: reason})
	// No goaway here: the carrier is shared and refcounted (temporary tunnels hold it too), so retiring
	// this live does not close it; a goaway would leave the edge treating a carrier still in use as
	// going away (prod 2026-10-26). Shutdown sends the goaways, when every carrier closes.
	s.setHub(l.key, nil, nil)
	if l.hub != nil {
		_ = l.hub.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), carrierDrainGrace)
	defer cancel()
	var err error
	if l.streams != nil {
		err = errors.Join(err, l.streams.Close(ctx))
	}
	if l.release != nil {
		err = errors.Join(err, l.release(ctx))
	}
	return err
}

func randomID(noun string) (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return noun + "_" + id.String(), nil
}

// measure returns the machine's time to every candidate that answered and keeps the round's times for the next control request. An edge
// with a relay on its machine is measured at the relay, under the relay's id.
func (s *Service) measure(ctx context.Context, candidates []edgeplacement.Candidate) ([]edgeplacement.Measurement, error) {
	if len(candidates) > edgeplacement.MaximumCandidates {
		return nil, edgeplacement.ErrInvalid
	}
	nodes, edges := make([]netlatency.Target, len(candidates)), make(map[string]bool, len(candidates))
	for i, c := range candidates {
		if _, _, err := net.SplitHostPort(c.ProbeAddress); err != nil || c.NodeID == "" || c.ProcessEpoch == "" {
			return nil, edgeplacement.ErrInvalid
		}
		nodes[i], edges[c.NodeID] = netlatency.Target{NodeID: cmp.Or(c.RelayNodeID, c.NodeID), Address: c.ProbeAddress}, true
	}
	var times []netlatency.Measurement
	err := errors.ErrUnsupported
	if s.config.Measure != nil {
		times, err = s.config.Measure(ctx, nodes)
	}
	if err != nil {
		times = netlatency.Measure(ctx, nodes, s.probeDial)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	byNode := make(map[string]int64, len(times))
	s.relayLatency = nil
	for _, t := range times {
		byNode[t.NodeID] = t.RTTMillis
		if !edges[t.NodeID] && len(s.relayLatency) < runtimewire.MaximumRelayLatencies {
			s.relayLatency = append(s.relayLatency, runtimewire.RelayLatency{NodeID: t.NodeID, RTTMilliseconds: t.RTTMillis})
		}
	}
	measurements := make([]edgeplacement.Measurement, 0, len(candidates))
	for i, c := range candidates {
		if rtt := byNode[nodes[i].NodeID]; rtt > 0 {
			measurements = append(measurements, edgeplacement.Measurement{Candidate: c, RTT: time.Duration(rtt) * time.Millisecond})
		}
	}
	s.latency = edgeLatencies(measurements)
	return measurements, nil
}

// edgeLatencies turns successful probe times into the report the server stores. A probe that failed
// has no measurement and is simply absent.
func edgeLatencies(measurements []edgeplacement.Measurement) []edgeLatency {
	out := make([]edgeLatency, 0, len(measurements))
	for _, measurement := range measurements {
		millis := max(1, measurement.RTT.Milliseconds())
		if millis > maximumLatencyMilliseconds || len(out) == maximumEdgeLatencies {
			continue
		}
		out = append(out, edgeLatency{NodeID: measurement.Candidate.NodeID, ProcessEpoch: measurement.Candidate.ProcessEpoch, RTTMilliseconds: millis})
	}
	return out
}

// edgeLatency is the machine's connect time to one edge candidate, in the server's wire shape.
type edgeLatency struct {
	NodeID          string `json:"node_id"`
	ProcessEpoch    string `json:"process_epoch"`
	RTTMilliseconds int64  `json:"rtt_ms"`
}

// The server's bounds on one report: it ignores anything above them.
const (
	maximumLatencyMilliseconds = 10000
	maximumEdgeLatencies       = 32
)
