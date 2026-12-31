//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
	"github.com/pinksaucepasta/paperboat/shared/updateobservation"
)

type runtimeObservationService struct {
	mu       sync.Mutex
	sender   *runtimeObservationSender
	interval time.Duration
	// heartbeat is the wait after a successful observation (zero uses interval): a change is sent at once, so an
	// unchanged machine reports only this slowly; its presence comes from the held machine-events wait, not from
	// these posts (PR-03: every 10 s was 0.1 req/s, the whole idle budget).
	heartbeat time.Duration
	// wake sends an observation at once: a machine event that moved a policy this POST's response carries.
	wake <-chan struct{}
	// servicesWake: the ports of some machine of the account changed. It matters only to a machine whose own ports the
	// server refused at the sharing limit, since another machine may have freed a place; every other machine ignores it.
	servicesWake <-chan struct{}
	// attached: somebody may have joined or left a terminal. The observation says which terminals are in use, and is
	// sent once attachmentSettle later if that changed, so that a reconnect in between sends nothing.
	attached <-chan struct{}
	timeout  time.Duration
	// servicesWatch is how often local listening ports are compared with the last announcement;
	// zero uses machineServicesWatchInterval.
	servicesWatch time.Duration
	cancel        context.CancelFunc
	done          chan struct{}
	// ownerStopped reports that the machine is going away, not being replaced: `pb daemon stop` (hostd's
	// owner-stopped flag) or hostd itself stopping (OS shutdown, uninstall, a service stop: hostd's goodbye
	// marker). The final observation is then the offline goodbye, so peers and the console see Offline at once
	// instead of after the server's offline cutoff. A handover to a new generation writes neither.
	ownerStopped func() bool
}

// OwnerStoppedFileEnv names hostd's owner-stopped flag for its workers (hostdproto.OwnerStoppedFile).
const OwnerStoppedFileEnv = "PAPERBOAT_OWNER_STOPPED_FILE"

// GoodbyeFileEnv names hostd's goodbye marker: hostd writes it when it stops for good (a stop signal) before it
// stops its workers, and removes it when it starts.
const GoodbyeFileEnv = "PAPERBOAT_GOODBYE_FILE"

func (s *runtimeObservationService) Start(ctx context.Context) error {
	if s.sender == nil || s.interval <= 0 || s.timeout <= 0 {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	initial, cancel := context.WithTimeout(ctx, s.timeout)
	err := s.sender.Send(initial)
	cancel()
	if err != nil {
		// Presence is the required part of this service. A first observation
		// can fail while credentials, DNS, or an auxiliary local store is
		// recovering. Do not let one transient failure make the optional
		// component disappear permanently: install the stable loop, which sends
		// again after the failure's own wait.
		reportRuntimeObservationAttempt(initial, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return nil
	}
	// Service.Start's context bounds startup only. The stable daemon owns the
	// accepted service until it calls Shutdown; tying the loop to the caller's
	// startup context silently stops machine presence after successful startup
	// on supervisors that cancel that context. Partial starts are still safe
	// because hostd always invokes Shutdown for an accepted or failed component.
	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel, s.done = stop, make(chan struct{})
	go s.loop(runCtx, s.done, err)
	return nil
}

// runtimeObservationHeartbeat is how long an unchanged machine goes between observations. Every change is sent at once,
// what the answer carries has topics that wake it, and presence is the held machine-events wait: this is only the net under
// those, and what renews the server's leases on the report (shared/machineservices MaximumReportGap).
const runtimeObservationHeartbeat = time.Hour

// runtimeObservationUnsettled is the wait after an observation the server took only in part, or while ENV observations wait
// to be sent.
const runtimeObservationUnsettled = 4 * time.Minute

// servicePlaceCheck is how often a machine whose ports were refused at the sharing limit asks for a place when the ports of
// the account's machines change.
const servicePlaceCheck = time.Minute

// runtimeObservationStatePoll is how often the local state an observation carries is compared with the last one sent.
// The comparison is local; only a difference makes a request.
const runtimeObservationStatePoll = 10 * time.Second

// attachmentSettle is how long after an attach or detach the observation is compared and sent.
const attachmentSettle = time.Second

// runtimeObservationMaxRetry caps the wait between observations while the server keeps failing them.
const runtimeObservationMaxRetry = time.Minute

// runtimeObservationReconnectRetry is the wait after an observation whose connection could not even
// be opened (DNS, route or connect failed): the server marks a silent machine offline after
// OfflineAfter and refuses descriptors for it, so presence is the first thing a machine whose network
// came back must report. Such a retry never reaches the server.
const runtimeObservationReconnectRetry = 2 * time.Second

// serverAnswered reports whether a failed observation reached the server and got a failing answer.
// Only those back off: failures that never reached the server cost it nothing.
func serverAnswered(err error) bool {
	var failure runtimeObservationFailure
	return errors.As(err, &failure) && failure.answered
}

// connectionNotOpened reports whether an observation failed before any connection to the server
// existed. A timeout on an open connection is not one: that server may be hung, and stays at the
// interval.
func connectionNotOpened(err error) bool {
	var dns *net.DNSError
	var network *net.OpError
	return errors.As(err, &dns) || errors.As(err, &network) && network.Op == "dial"
}

// runtimeObservationWait is the wait before the next observation after err (nil on success) and
// failures consecutive answered failures.
func (s *runtimeObservationService) runtimeObservationWait(err error, failures int) time.Duration {
	switch {
	case failures > 1:
		return backoff.Retry(failures-1, s.interval, runtimeObservationMaxRetry)
	case err != nil && !serverAnswered(err) && connectionNotOpened(err):
		return backoff.Jitter(runtimeObservationReconnectRetry)
	case err != nil:
		return backoff.Jitter(s.interval)
	}
	return backoff.Jitter(s.successWait())
}

func (s *runtimeObservationService) successWait() time.Duration {
	if s.heartbeat > runtimeObservationUnsettled && s.sender.unsettled.Load() {
		return runtimeObservationUnsettled
	}
	if s.heartbeat > 0 {
		return s.heartbeat
	}
	return s.interval
}

// started is the first observation's error: a failed one is retried after an interval, not after the heartbeat (a machine
// whose start met a slow server stayed offline for 2-6 minutes).
func (s *runtimeObservationService) loop(ctx context.Context, done chan<- struct{}, started error) {
	defer close(done)
	// The next observation follows the interval with jitter, so a fleet that reconnected together (a
	// server deploy) does not report in lockstep; consecutive failures the server answered back off to
	// runtimeObservationMaxRetry instead of every machine asking a failing server every interval.
	next := time.NewTimer(s.runtimeObservationWait(started, 0))
	defer next.Stop()
	failures := 0
	watchEvery := s.servicesWatch
	if watchEvery <= 0 {
		watchEvery = machineServicesWatchInterval
	}
	watch := time.NewTicker(watchEvery)
	defer watch.Stop()
	pollEvery := runtimeObservationStatePoll
	if s.servicesWatch > 0 {
		pollEvery = s.servicesWatch
	}
	statePoll := time.NewTicker(pollEvery)
	defer statePoll.Stop()
	send := func() error {
		sendCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		err := s.sender.Send(sendCtx)
		if err != nil {
			reportRuntimeObservationAttempt(sendCtx, err)
		}
		if serverAnswered(err) {
			failures++
		} else {
			failures = 0
		}
		return err
	}
	wakeSend := func() {
		next.Reset(s.runtimeObservationWait(send(), failures))
		// The response just applied the policy that woke us: a port it lists is announced now, not at the next
		// watch tick (2 s Linux, 5 s Windows, 10 s macOS).
		if failures == 0 && s.sender.machineServicesChanged(ctx) {
			next.Reset(s.runtimeObservationWait(send(), failures))
		}
	}
	var placeChecked time.Time
	var settled <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
			err := send()
			next.Reset(s.runtimeObservationWait(err, failures))
		case <-watch.C:
			if s.sender.machineServicesChanged(ctx) {
				next.Reset(s.runtimeObservationWait(send(), failures))
			}
		case <-s.attached:
			if settled == nil {
				settled = time.After(attachmentSettle)
			}
		case <-settled:
			settled = nil
			if failures == 0 && s.sender.observationChanged(ctx) {
				next.Reset(s.runtimeObservationWait(send(), failures))
			}
		case <-statePoll.C:
			// A change of anything the observation carries (availability, update state, capabilities, ports) is sent
			// at once; a failing server is not asked again until its backoff ends.
			if failures == 0 && s.sender.observationChanged(ctx) {
				next.Reset(s.runtimeObservationWait(send(), failures))
			}
		case <-s.wake:
			wakeSend()
		case <-s.servicesWake:
			if s.sender.machineServicesRefused() && time.Since(placeChecked) >= servicePlaceCheck {
				placeChecked = time.Now()
				wakeSend()
			}
		}
	}
}

func (s *runtimeObservationService) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	var waitErr error
	select {
	case <-done:
	case <-ctx.Done():
		waitErr = ctx.Err()
	}
	if s.sender.retired.Load() { // the next worker speaks for the machine
		return waitErr
	}
	// The last observation (the goodbye of `pb daemon stop`) is sent even when the caller's context ended: it is
	// bounded by the service's own timeout, and a machine that never says goodbye shows online until the server's
	// OfflineAfter (60 s).
	final, stop := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
	defer stop()
	if s.ownerStopped != nil && s.ownerStopped() {
		return errors.Join(waitErr, s.sender.sendOffline(final))
	}
	return errors.Join(waitErr, s.sender.Send(final))
}

// sendOffline is the signed goodbye: the server marks this machine offline now (an older server ignores the field
// and records an ordinary observation, the previous behaviour).
func (s *runtimeObservationSender) sendOffline(ctx context.Context) error {
	body, err := json.Marshal(struct {
		EnvironmentID   string    `json:"environment_id"`
		ResourceID      string    `json:"resource_id"`
		ReporterVersion string    `json:"reporter_version"`
		SampledAt       time.Time `json:"sampled_at"`
		Offline         bool      `json:"offline"`
	}{s.environmentID, s.machineID, s.reporterVersion, serverclock.Now().UTC(), true})
	if err != nil {
		return err
	}
	return s.post(ctx, body)
}

func (s *runtimeObservationSender) post(ctx context.Context, body []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	token, err := s.tokens.Token(ctx)
	if err != nil {
		return runtimeObservationFailure{stage: "peer_authority", cause: err}
	}
	operationID, err := s.operationID()
	if err != nil {
		return err
	}
	proof, err := s.proofs.Proof(ctx, operationID, http.MethodPost, "/v1/runtime-observations", body)
	if err != nil {
		return runtimeObservationFailure{stage: "peer_authority", cause: err}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Protocol", buildinfo.ProtocolVersion) // stored with reporter_version on the machine
	response, err := s.client.Do(request)
	if err != nil {
		return runtimeObservationFailure{stage: "control_request", cause: err}
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return runtimeObservationFailure{stage: "control_request", cause: errorreport.HTTPStatusFailure(response), answered: true}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	return nil
}

type runtimeObservationSender struct {
	sshUnreachable                                      func() bool // the machine's sshd does not answer (managedSSHService.ServerUnreachable)
	machineServicesDiscover                             func(context.Context) ([]machineservices.Service, error)
	machineServicesMu                                   sync.Mutex
	machineServiceGrants                                machineServiceGrants // server authorizations of private machine-service streams
	sentMu                                              sync.Mutex
	sentDigest                                          [32]byte
	unsettled                                           atomic.Bool // the last observation is to be repeated soon (runtimeObservationUnsettled)
	machineServicesScan                                 []machineservices.Service
	machineServicesScanErr                              error
	machineServicesScanAt                               time.Time
	machineServicesAbsent                               portAbsences // guarded by machineServicesMu
	machineServicesFaultMu                              sync.Mutex
	machineServicesFaults                               [2]errorreport.Fault
	machineServicesPolicy                               clientapi.MachineServicesPolicy
	machineServicesPorts, machineServicesUDPPorts       []clientapi.MachineServicePort
	machineServicesGeneration                           uint64
	machineServicesHanded                               machineServicesHandover // the announcement this worker continues; set before it runs
	machineServicesHandoverPath                         string                  // where the next worker finds it; empty keeps none
	machineServicesRecorded                             []byte                  // what that file holds, guarded by machineServicesMu
	machineServicesConflictAt                           time.Time               // the first refusal as stale since the last accepted one, guarded by machineServicesMu
	retired                                             atomic.Bool             // the next worker took over (Retire)
	machineServicesLimitShown                           bool                    // the service-limit refusal was printed this episode
	machineServicesLimitOut                             io.Writer               // tests; nil is stderr
	machineServicesNoticeSynced                         bool                    // the notice file matches the last response
	machineServicesNoticePath                           string                  // MachineServicesNoticeFile under the state root
	endpoint, environmentID, machineID, reporterVersion string
	reporterSHA256                                      string // of the running executable, computed once at daemon start
	tokens                                              interface {
		Token(context.Context) (string, error)
	}
	proofs interface {
		Proof(context.Context, string, string, string, []byte) ([]byte, error)
	}
	operationID  func() (string, error)
	client       *http.Client
	availability interface {
		Observation(context.Context) *availability.Observation
	}
	updater                updateStateSource
	layers                 interface{ FlushLayerObservations(context.Context) error }
	receiptPath            string
	installationGeneration uint64
	workerGeneration       uint64
	osBootID               string
	lazyBootID             string
	lazyStartedAt          time.Time
	startedMu              sync.Mutex
	startedServer          time.Time // lazyStartedAt on the server's clock, fixed once the offset is known
	serviceScope           string
	// recorded, when set, is closed once the server took this worker's first report.
	recorded     chan struct{}
	recordedOnce sync.Once
	// carriers is the agent's runtime carrier set; its hubs decide the reported connector_state.
	carriers interface {
		Hubs() ([]*tunnellease.DataCarrierLeaseHub, <-chan struct{})
	}
	transferPolicy *filetransfer.PolicyStore
	// terminals is the host's session manager: each observation carries its sessions' states and attachments, so
	// the server's lists show them without asking the host through an edge, and the answer names the sessions users
	// closed or deleted, which the host then closes or deletes.
	terminals interface {
		ListAll() (snapshots []session.Snapshot, all bool)
		Close(context.Context, string) (session.Snapshot, error)
		Delete(string) error
	}
	// ordering holds the sessions whose order is still being applied: a session stuck past one observation is not
	// ordered again until it finishes, so stragglers stay at most one per session.
	orderingMu             sync.Mutex
	ordering               map[string]bool
	deletedTerminals       []string // deleted by order and not reported yet, at most MaxDeletedTerminals; guarded by orderingMu
	capabilities           []string
	capabilitiesController *machineCapabilityController
	environmentFaultMu     sync.Mutex
	environmentFaults      [4]errorreport.Fault
}

func (s *runtimeObservationSender) Send(ctx context.Context) error {
	return s.send(ctx)
}

// observationSnapshot is the body of one observation and a digest of it without its timestamps: two observations
// of an unchanged machine differ only in the times they were taken.
type observationSnapshot struct {
	body   []byte
	digest [32]byte
	now    time.Time
	// terminals are the sessions the body lists, with their states; the server's orders are applied only to these.
	terminals map[string]session.State
	deleted   []string                           // the deleted terminals the body names, forgotten once the server took it
	services  *clientapi.MachineServicesSnapshot // the port announcement the body carries; nil when it carries none
}

// snapshot reads the local state an observation carries; the port scan it reuses is at most within old.
func (s *runtimeObservationSender) snapshot(ctx context.Context, within time.Duration) (observationSnapshot, error) {
	// The server compares these times with its own clock (X-27): a machine whose clock is off reports the server's.
	now := serverclock.Now().UTC()
	availabilityState := availabilityObservation(ctx, s.availability)
	if availabilityState != nil {
		shifted := *availabilityState
		shifted.ObservedAt = shifted.ObservedAt.Add(serverclock.Offset())
		availabilityState = &shifted
	}
	var updaterState *rootupdate.Status
	var updaterErr error
	if s.updater != nil {
		status, err := s.updater.UpdateState(ctx)
		if err != nil {
			updaterErr = err
		} else {
			updaterState = &status
		}
	}
	terminalStates, partial, listed, deleted := s.terminalStates()
	services := s.machineServicesObservationWithin(ctx, within)
	if s.leavesMachineServices(time.Now()) {
		services = nil
	}
	body, err := json.Marshal(struct {
		MachineServices    *clientapi.MachineServicesSnapshot `json:"machine_services,omitempty"`
		LazyRuntime        *lazyRuntimeObservation            `json:"lazy_runtime,omitempty"`
		EnvironmentID      string                             `json:"environment_id"`
		ResourceID         string                             `json:"resource_id"`
		ReporterVersion    string                             `json:"reporter_version"`
		ReporterSHA256     string                             `json:"reporter_sha256,omitempty"`
		SampledAt          time.Time                          `json:"sampled_at"`
		Availability       *availability.Observation          `json:"availability,omitempty"`
		RuntimeDiagnostics *runtimeDiagnosticsObservation     `json:"runtime_diagnostics,omitempty"`
		Update             *runtimeUpdateObservation          `json:"update,omitempty"`
		TerminalSessions   []terminalStateObservation         `json:"terminal_sessions"`                   // null when the list could not be read
		TerminalsPartial   bool                               `json:"terminal_sessions_partial,omitempty"` // terminals may be missing in it
	}{
		MachineServices:    services,
		LazyRuntime:        s.lazyRuntimeObservation(),
		EnvironmentID:      s.environmentID,
		ResourceID:         s.machineID,
		ReporterVersion:    s.reporterVersion,
		ReporterSHA256:     s.reporterSHA256,
		SampledAt:          now,
		Availability:       availabilityState,
		RuntimeDiagnostics: s.runtimeDiagnostics(now, s.layers != nil),
		Update:             s.updateObservationFrom(now, availabilityState, updaterState, updaterErr),
		TerminalSessions:   terminalStates,
		TerminalsPartial:   partial,
	})
	if err != nil {
		return observationSnapshot{}, err
	}
	return observationSnapshot{body: body, digest: timelessDigest(body), now: now, terminals: listed, deleted: deleted, services: services}, nil
}

// observationChanged reports whether the local state differs from the last observation the server accepted.
func (s *runtimeObservationSender) observationChanged(ctx context.Context) bool {
	snapshot, err := s.snapshot(ctx, machineServicesWatchInterval)
	if err != nil {
		return false
	}
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	return snapshot.digest != s.sentDigest
}

// timelessDigest hashes a JSON observation with every timestamp string and operation id removed.
func timelessDigest(body []byte) [32]byte {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return sha256.Sum256(body)
	}
	normalized, err := json.Marshal(dropTimestamps(value))
	if err != nil {
		return sha256.Sum256(body)
	}
	return sha256.Sum256(normalized)
}

func dropTimestamps(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if key == "operation_id" { // update.operation_id carries the sample's nanosecond clock
				delete(typed, key)
				continue
			}
			if text, ok := child.(string); ok {
				if _, err := time.Parse(time.RFC3339Nano, text); err == nil {
					delete(typed, key)
					continue
				}
			}
			typed[key] = dropTimestamps(child)
		}
	case []any:
		for index, child := range typed {
			typed[index] = dropTimestamps(child)
		}
	}
	return value
}

func (s *runtimeObservationSender) send(ctx context.Context) error {
	return s.sendObservation(ctx, true)
}

// sendObservation sends one observation and applies the answer; resendForOrders allows one more send right after
// terminal session orders changed a session.
func (s *runtimeObservationSender) sendObservation(ctx context.Context, resendForOrders bool) error {
	var flushed error
	if s.layers != nil {
		flushed = s.layers.FlushLayerObservations(ctx)
		s.observeEnvironmentFailure(ctx, 0, flushed)
	}
	snapshot, err := s.snapshot(ctx, machineServicesWatchInterval)
	if err != nil {
		return err
	}
	body := snapshot.body
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	token, err := s.tokens.Token(ctx)
	if err != nil {
		return runtimeObservationFailure{stage: "peer_authority", cause: err}
	}
	operationID, err := s.operationID()
	if err != nil {
		return err
	}
	proof, err := s.proofs.Proof(ctx, operationID, http.MethodPost, "/v1/runtime-observations", body)
	if err != nil {
		return runtimeObservationFailure{stage: "peer_authority", cause: err}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Protocol", buildinfo.ProtocolVersion) // stored with reporter_version on the machine
	response, err := s.client.Do(request)
	if err != nil {
		return runtimeObservationFailure{stage: "control_request", cause: err}
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 8<<20+1))
	defer func() {
		for index := range responseBody {
			responseBody[index] = 0
		}
	}()
	if readErr != nil {
		return runtimeObservationFailure{stage: "delivery", cause: readErr}
	}
	if len(responseBody) > 8<<20 {
		return errors.New("runtime observation response is invalid")
	}
	if response.StatusCode == http.StatusUnauthorized {
		// The control plane refused the runtime credential (a withdrawn signing key): renew it at once.
		if rejected, ok := s.tokens.(interface{ CredentialRejected(string) }); ok {
			rejected.CredentialRejected(token)
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if response.StatusCode == http.StatusConflict && refusedWith(responseBody, machineServicesConflictCode) {
			s.machineServicesConflict(time.Now())
		} else {
			s.applyMachineServicesPolicy(nil)
		}
		return runtimeObservationFailure{stage: "control_request", cause: errorreport.HTTPStatusFailure(response), answered: true}
	}
	if s.recorded != nil {
		s.recordedOnce.Do(func() { close(s.recorded) })
	}
	s.sentMu.Lock()
	s.sentDigest = snapshot.digest
	s.sentMu.Unlock()
	s.forgetDeletedTerminals(snapshot.deleted)
	s.unsettled.Store(flushed != nil || observationRejected(responseBody))
	s.applyMachineServicesPolicy(responseBody)
	if machineServicesRejected(responseBody) {
		s.recordMachineServicesHandover(nil)
	} else if snapshot.services != nil {
		s.recordMachineServicesHandover(snapshot.services)
	}
	if s.transferPolicy != nil {
		if err := applyRuntimeTransferPolicy(responseBody, s.transferPolicy); err != nil {
			return err
		}
	}
	if s.capabilitiesController != nil {
		sshBefore := s.capabilitiesController.Enabled("ssh.v1")
		if err := applyRuntimeMachineCapabilities(ctx, responseBody, s.capabilitiesController); err != nil {
			return err
		}
		// The observation reports ssh_host while managed SSH is on: send the changed one now, not at the next poll
		// (the server routes SSH by it). The second answer carries the same policy, so this runs once.
		if s.capabilitiesController.Enabled("ssh.v1") != sshBefore {
			return s.sendObservation(ctx, resendForOrders)
		}
	}
	if s.receiptPath != "" {
		if err := writeServerHeartbeatReceipt(s.receiptPath, serverHeartbeatReceipt{Schema: serverHeartbeatSchema, WorkerGeneration: s.workerGeneration, ReporterVersion: s.reporterVersion, AcceptedAt: time.Now().UTC()}); err != nil {
			return err
		}
	}
	// Last and never fatal: a shell slow to end must not hold back the policies above. A session the orders closed or
	// deleted is reported once more now, so the server settles it at once instead of at the next poll.
	// The re-send is a courtesy: this observation was accepted, and the next state poll reports the change anyway.
	if s.applyTerminalSessionOrders(ctx, responseBody, snapshot.terminals) && resendForOrders && ctx.Err() == nil {
		if err := s.sendObservation(ctx, false); err != nil {
			reportRuntimeObservationAttempt(ctx, err)
		}
	}
	return nil
}

// observationRejected reports whether the server took the observation without one of its parts. Ports refused at the sharing
// limit are not one: those wait for a place (servicesWake).
func observationRejected(body []byte) bool {
	return slices.ContainsFunc(rejectedObservations(body), func(part string) bool { return part != "machine_services" })
}

// machineServicesRejected reports whether the server took the observation without its port announcement.
func machineServicesRejected(body []byte) bool {
	return slices.Contains(rejectedObservations(body), "machine_services")
}

func rejectedObservations(body []byte) []string {
	var answer struct {
		Data struct {
			Rejections []struct {
				Observation string `json:"observation"`
			} `json:"auxiliary_rejections"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return nil
	}
	parts := make([]string, 0, len(answer.Data.Rejections))
	for _, rejection := range answer.Data.Rejections {
		parts = append(parts, rejection.Observation)
	}
	return parts
}

// refusedWith reports whether a failing answer names code.
func refusedWith(body []byte, code string) bool {
	var answer struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &answer) == nil && answer.Error.Code == code
}

type runtimeObservationFailure struct {
	stage string
	cause error
	// answered is set when the server returned a failing status.
	answered bool
}

func (runtimeObservationFailure) Error() string                   { return "runtime observation failed" }
func (failure runtimeObservationFailure) Unwrap() error           { return failure.cause }
func (failure runtimeObservationFailure) DiagnosticStage() string { return failure.stage }
func (runtimeObservationFailure) DiagnosticCode() string          { return "control_request_failed" }

func reportRuntimeObservationAttempt(ctx context.Context, err error) {
	if errorreport.HTTPAttemptObserved(err) {
		return
	}
	errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "runtime_observation", "reconciliation", "control_request_failed", err)
}

// Four producer-owned phases bound the retained retry classifications. Only a
// changed fault or actual successful recovery produces another local event.
func (s *runtimeObservationSender) observeEnvironmentFailure(ctx context.Context, phase int, err error) {
	stage := "reconciliation"
	if phase < 2 {
		stage = "diagnostic_storage"
	}
	fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "config_sync", stage, "environment_sync_failed", err)
	if fault.Outcome == "canceled" {
		return
	}
	s.environmentFaultMu.Lock()
	previous := s.environmentFaults[phase]
	s.environmentFaults[phase] = fault
	s.environmentFaultMu.Unlock()
	if err == nil {
		if previous.Code != "" {
			errorreport.Current().Lifecycle(ctx, "config", "config_sync", "recovered", "success")
			if local := diagnostics.FromContext(ctx); local != nil {
				_ = local.RecordWithSupportReference(stage, "recovered", "info", supportref.FromContext(ctx), map[string]string{"component": "paperboat-daemon", "operation": "config_sync"})
			}
		}
		return
	}
	if previous.Code == fault.Code && previous.Stage == fault.Stage && previous.Cause == fault.Cause && previous.Errno == fault.Errno && previous.HTTPStatus == fault.HTTPStatus {
		return
	}
	errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "config_sync", stage, "environment_sync_failed", err)
}

type lazyRuntimeObservation struct {
	Schema                 string    `json:"schema"`
	BootID                 string    `json:"boot_id"`
	InstallationGeneration uint64    `json:"installation_generation"`
	StartedAt              time.Time `json:"started_at"`
}

type terminalStateObservation struct {
	ID         string        `json:"id"`
	State      session.State `json:"state"`
	Generation uint64        `json:"generation"` // the server ends a share whose process restarted
	InUse      bool          `json:"in_use"`     // somebody is attached; lists put those first
	// Attention is "needs_you" or "done" while the owner is to be told so on their phone; the words stay here.
	Attention string `json:"attention,omitempty"`
}

const (
	// maxTerminalSessionOrders bounds one answer: the sessions the report listed and some deletes of unlisted ones.
	maxTerminalSessionOrders = terminalprotocol.MaxListedTerminals + terminalprotocol.MaxDeletedTerminals
	// maxParallelTerminalOrders bounds the sessions closed at once (each may wait for its shell to end).
	maxParallelTerminalOrders = 8
)

// terminalStates is each session's lifecycle state, process generation and whether anybody is attached; a change (create,
// exit, close, restart) is sent at the next state poll, the first attach and the last detach within attachmentSettle.
// Who is attached stays on the machine (shared/terminaldetails). It also returns the listed
// states by ID, the terminals deleted by order since the last report, which out names as deleted, and whether out may lack terminals.
func (s *runtimeObservationSender) terminalStates() (out []terminalStateObservation, partial bool, listed map[string]session.State, deleted []string) {
	if s.terminals == nil {
		return nil, false, nil, nil
	}
	s.orderingMu.Lock()
	deleted = slices.Clone(s.deletedTerminals)
	s.orderingMu.Unlock()
	snapshots, all := s.terminals.ListAll()
	if snapshots == nil {
		return nil, false, nil, nil // the list could not be read: an empty one would tell the server that every terminal is gone
	}
	out, listed = make([]terminalStateObservation, 0, len(snapshots)+len(deleted)), make(map[string]session.State, len(snapshots))
	for _, snapshot := range snapshots {
		if snapshot.State == session.Deleted {
			continue // still being deleted: the server reads "deleted" as done
		}
		out = append(out, terminalStateObservation{ID: snapshot.ID, State: snapshot.State, Generation: snapshot.Generation, InUse: len(snapshot.Participants) > 0, Attention: snapshot.Notice})
		listed[snapshot.ID] = snapshot.State
	}
	for _, id := range deleted {
		if _, still := listed[id]; !still {
			out = append(out, terminalStateObservation{ID: id, State: session.Deleted})
		}
	}
	return out, !all, listed, deleted
}

// rememberDeletedTerminal keeps id for the next report. One there is no room for is ordered again, and then unknown.
func (s *runtimeObservationSender) rememberDeletedTerminal(id string) {
	s.orderingMu.Lock()
	defer s.orderingMu.Unlock()
	if len(s.deletedTerminals) < terminalprotocol.MaxDeletedTerminals && !slices.Contains(s.deletedTerminals, id) {
		s.deletedTerminals = append(s.deletedTerminals, id)
	}
}

func (s *runtimeObservationSender) forgetDeletedTerminals(reported []string) {
	s.orderingMu.Lock()
	defer s.orderingMu.Unlock()
	s.deletedTerminals = slices.DeleteFunc(s.deletedTerminals, func(id string) bool { return slices.Contains(reported, id) })
}

// applyTerminalSessionOrders closes or deletes the sessions the server's answer names (a user closed or deleted them;
// the server asks no edge to do it). A close is for a session the observation listed; a delete also for one it left out,
// and the next report names what was deleted. Orders run in parallel, at most
// maxParallelTerminalOrders at a time, and the wait ends with ctx (the observation's timeout): an order still running
// then finishes on its own, and its session is not ordered again meanwhile. A session that is starting or restarting
// is left for a later answer (Close refuses it). A failure is reported, and the server orders it again in its next
// answer; a session that changes later is reported by the next state poll. It reports whether any session changed
// within the wait.
func (s *runtimeObservationSender) applyTerminalSessionOrders(ctx context.Context, body []byte, listed map[string]session.State) bool {
	if s.terminals == nil {
		return false
	}
	var answer struct {
		Data struct {
			Orders []struct {
				ID     string `json:"id"`
				Action string `json:"action"`
			} `json:"terminal_session_orders"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || len(answer.Data.Orders) > maxTerminalSessionOrders {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "runtime_observation", "reconciliation", "internal_failure", errors.New("read the server's terminal session orders: the answer is invalid"))
		return false
	}
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		applied bool
	)
	slots := make(chan struct{}, maxParallelTerminalOrders)
dispatch:
	for _, order := range answer.Data.Orders {
		state, found := listed[order.ID]
		if !found && order.Action != "delete" || state == session.Creating || state == session.Restarting || !s.startOrdering(order.ID) {
			continue // not one that Close refuses or whose last order still runs
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			s.finishOrdering(order.ID)
			break dispatch
		}
		wg.Add(1)
		go func() {
			defer func() { <-slots; s.finishOrdering(order.ID); wg.Done() }()
			err := s.applyTerminalSessionOrder(ctx, order.ID, order.Action)
			gone := errors.Is(err, session.ErrSessionUnknown) // what the server wants is already true
			if order.Action == "delete" && (err == nil || gone) {
				s.rememberDeletedTerminal(order.ID)
				err, gone = nil, false // the server still has to learn it
			}
			switch {
			case gone:
			case err != nil:
				errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "runtime_observation", "reconciliation", "internal_failure", fmt.Errorf("%s terminal session %s the server ordered: %w", order.Action, order.ID, err))
			default:
				mu.Lock()
				applied = true
				mu.Unlock()
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	mu.Lock()
	defer mu.Unlock()
	return applied
}

// startOrdering claims id for one order; it is false while an earlier order of id still runs.
func (s *runtimeObservationSender) startOrdering(id string) bool {
	s.orderingMu.Lock()
	defer s.orderingMu.Unlock()
	if s.ordering[id] {
		return false
	}
	if s.ordering == nil {
		s.ordering = map[string]bool{}
	}
	s.ordering[id] = true
	return true
}

func (s *runtimeObservationSender) finishOrdering(id string) {
	s.orderingMu.Lock()
	defer s.orderingMu.Unlock()
	delete(s.ordering, id)
}

// applyTerminalSessionOrder closes the session first, bounded by ctx, also for a delete: Delete itself would close a
// live session without a deadline.
func (s *runtimeObservationSender) applyTerminalSessionOrder(ctx context.Context, id, action string) error {
	if action != "close" && action != "delete" {
		return fmt.Errorf("unknown action %q", action)
	}
	_, err := s.terminals.Close(ctx, id)
	// Close reaches only listed sessions of a process that answers; Delete also the history of one that has ended.
	ended := errors.Is(err, session.ErrSessionUnknown) || errors.Is(err, session.ErrOwnerUnavailable)
	if action == "close" || err != nil && !ended {
		return err
	}
	return s.terminals.Delete(id)
}

func (s *runtimeObservationSender) lazyRuntimeObservation() *lazyRuntimeObservation {
	if s.lazyBootID == "" || s.installationGeneration == 0 || s.lazyStartedAt.IsZero() {
		return nil
	}
	return &lazyRuntimeObservation{Schema: "paperboat.lazy-runtime/v1", BootID: s.lazyBootID, InstallationGeneration: s.installationGeneration, StartedAt: s.startedOnServerClock()}
}

type runtimeUpdateObservation = updateobservation.Observation

func (s *runtimeObservationSender) updateObservationFrom(now time.Time, availabilityState *availability.Observation, updaterState *rootupdate.Status, updaterErr error) *runtimeUpdateObservation {
	if s.reporterVersion == "" || s.installationGeneration == 0 || s.workerGeneration == 0 || s.osBootID == "" {
		return nil
	}
	state, target, errorCode := "healthy", "", ""
	channel := "custom"
	if buildinfo.Distribution == "official" {
		channel = releaseindex.Channel() // the channel the updater follows (bootstrap.verifiedIndex)
	}
	var rollbackCount uint64
	if updaterErr != nil {
		return &runtimeUpdateObservation{
			Schema: "paperboat.update-observation/v1", State: "failed", CurrentVersion: s.reporterVersion,
			TargetVersion: s.reporterVersion, Channel: channel, OperationID: "update-" + strconv.FormatUint(s.workerGeneration, 10) + "-" + strconv.FormatInt(now.UnixNano(), 10),
			InstallationGeneration: s.installationGeneration, WorkerGeneration: s.workerGeneration, OSBootID: s.osBootID,
			ErrorCode: "updater_unavailable", ObservedAt: now,
		}
	}
	if updaterState != nil {
		// paperboatd's updater (rootupdate) is authoritative for the installed version.
		currentVersion := s.reporterVersion
		if updaterState.Version != "" {
			currentVersion = updaterState.Version
		}
		state, target, errorCode = updateStateOf(*updaterState, currentVersion)
		return &runtimeUpdateObservation{
			Schema: "paperboat.update-observation/v1", State: state, CurrentVersion: currentVersion, TargetVersion: target,
			Channel: channel, OperationID: "update-" + strconv.FormatUint(s.workerGeneration, 10) + "-" + strconv.FormatInt(now.UnixNano(), 10),
			InstallationGeneration: s.installationGeneration, WorkerGeneration: s.workerGeneration, OSBootID: s.osBootID,
			ErrorCode: errorCode, ObservedAt: now,
		}
	}
	if availabilityState != nil {
		if availabilityState.UpdateHealth == "unknown" {
			return nil
		}
		rollbackCount = availabilityState.UpdateRollbacks
		if availabilityState.UpdateHealth == "recovery_required" {
			state, target, errorCode = "failed", s.reporterVersion, "recovery_required"
		}
	}
	return &runtimeUpdateObservation{
		Schema:                 "paperboat.update-observation/v1",
		State:                  state,
		CurrentVersion:         s.reporterVersion,
		TargetVersion:          target,
		Channel:                channel,
		OperationID:            "update-" + strconv.FormatUint(s.workerGeneration, 10) + "-" + strconv.FormatInt(now.UnixNano(), 10),
		InstallationGeneration: s.installationGeneration,
		WorkerGeneration:       s.workerGeneration,
		OSBootID:               s.osBootID,
		RollbackCount:          rollbackCount,
		ErrorCode:              errorCode,
		ObservedAt:             now,
	}
}

// updateStateOf is the wire state, target and code of the local updater's state. An update of the named version that failed
// here outranks its waiting; a newer named version outranks an old failure.
func updateStateOf(status rootupdate.Status, current string) (state, target, code string) {
	last := status.Last
	failed := last != nil && (last.Result == "failed" || last.Result == "rolled_back") && (status.State == "" || last.To == status.Available)
	switch {
	case status.Pending != nil && status.Pending.To != "":
		// Installed and restarting into it; confirmed or rolled back at paperboatd's next start.
		return "activating", status.Pending.To, ""
	case failed && releaseindex.IsVersion(last.To):
		return last.Result, last.To, "update_failed"
	case failed:
		return "failed", current, "update_failed"
	}
	switch status.State {
	case "waiting":
		return "deferred", status.Available, ""
	case "available":
		return "deferred", status.Available, updateobservation.AutomaticOff
	case "needed":
		return "deferred", status.Available, updateobservation.BelowMinimum
	case "held":
		code := updateobservation.WaitingSSH
		switch status.Held {
		case localapi.BusyForward:
			code = updateobservation.WaitingTunnel
		case localapi.BusyFileTransfer:
			code = updateobservation.WaitingTransfer
		}
		return "deferred", status.Available, code
	case "withdrawn":
		return "deferred", status.ServerVersion, updateobservation.VersionWithdrawn
	case "unknown":
		return "deferred", status.ServerVersion, updateobservation.VersionUnknown
	}
	return "healthy", "", ""
}

type runtimeDiagnosticsObservation struct {
	Capabilities       []string  `json:"capabilities"`
	WorkerGeneration   uint64    `json:"worker_generation"`
	OSBootID           string    `json:"os_boot_id"`
	ConnectorState     string    `json:"connector_state"`
	WorkerServiceScope string    `json:"worker_service_scope"`
	ObservedAt         time.Time `json:"observed_at"`
}

func (s *runtimeObservationSender) runtimeDiagnostics(observedAt time.Time, environmentEnabled bool) *runtimeDiagnosticsObservation {
	if s.workerGeneration < 1 || s.osBootID == "" || s.carriers == nil {
		return nil
	}
	state := "unavailable"
	if hubs, _ := s.carriers.Hubs(); len(hubs) > 0 {
		state = "ready"
	}
	capabilities := append([]string(nil), s.capabilities...)
	if len(capabilities) == 0 {
		capabilities = []string{"file_receive", "tunnel_host", "terminal_host", "session_host", "keep_awake"}
	}
	if environmentEnabled && !slices.Contains(capabilities, "environment_injection") {
		capabilities = append(capabilities, "environment_injection")
	}
	if s.sshUnreachable != nil && s.sshUnreachable() {
		capabilities = append(capabilities, "ssh_unreachable")
	}
	// Managed SSH is offered only while the policy leaves it on here (the server routes SSH operations by it).
	if s.capabilitiesController.Enabled("ssh.v1") && !slices.Contains(capabilities, "ssh_host") {
		capabilities = append(capabilities, "ssh_host")
	}
	return &runtimeDiagnosticsObservation{Capabilities: capabilities, WorkerGeneration: s.workerGeneration, OSBootID: s.osBootID, ConnectorState: state, WorkerServiceScope: s.serviceScope, ObservedAt: observedAt}
}

const serverHeartbeatSchema = "paperboat.server-heartbeat/v1"

type serverHeartbeatReceipt struct {
	Schema           string    `json:"schema"`
	WorkerGeneration uint64    `json:"worker_generation"`
	ReporterVersion  string    `json:"reporter_version"`
	AcceptedAt       time.Time `json:"accepted_at"`
}

func writeServerHeartbeatReceipt(path string, receipt serverHeartbeatReceipt) error {
	if !filepath.IsAbs(path) || receipt.WorkerGeneration < 1 || receipt.ReporterVersion == "" || receipt.AcceptedAt.IsZero() {
		return ErrProductionInvalid
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrProductionInvalid
	}
	return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true})
}

func availabilityObservation(ctx context.Context, source interface {
	Observation(context.Context) *availability.Observation
}) *availability.Observation {
	if source == nil {
		return nil
	}
	return source.Observation(ctx)
}

// startedOnServerClock is the process start time on the server's clock. The server accepts a changed started_at
// within one boot only as a restart, so once the offset is known the value never changes: a clock stepped later
// moves the offset, not the moment the process started (X-27: every observation after a +10 min jump was refused 409).
func (s *runtimeObservationSender) startedOnServerClock() time.Time {
	s.startedMu.Lock()
	defer s.startedMu.Unlock()
	if !s.startedServer.IsZero() {
		return s.startedServer
	}
	started := s.lazyStartedAt.UTC().Add(serverclock.Offset())
	if serverclock.Learned() {
		s.startedServer = started
	}
	return started
}
