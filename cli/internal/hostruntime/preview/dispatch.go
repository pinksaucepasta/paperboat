package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	"github.com/pinksaucepasta/paperboat/shared/previewdispatch"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const PreviewDispatchKind = "preview_dispatch"

var (
	ErrDispatchInvalid  = errors.New("invalid preview dispatch")
	ErrDispatchConflict = errors.New("preview dispatch conflicts with an existing operation")
	// ErrDispatchNotServed: the server has not seen any edge serve the preview's route yet.
	ErrDispatchNotServed   = errors.New("preview route is not served by an edge yet")
	ErrDispatchUnavailable = errors.New("preview dispatch carrier unavailable")
)

// DispatchRequest is the secret-free, operation-bound instruction delivered by paperboat-server to the
// selected online machine; the wire document is shared with the server. LeaseETag is transport metadata
// required for generation-safe renew and stop calls.
type DispatchRequest struct {
	previewdispatch.Request
}

// DispatchOutcome is safe to return to the control plane. Readiness remains
// authoritative on paperboat-server and is never inferred from acceptance.
type DispatchOutcome = previewdispatch.Outcome

// leaseTarget is the wire target as a lease target (the lease's PublicHost is a local, unserialized field).
func leaseTarget(t previewdispatch.Target) LeaseTarget {
	return LeaseTarget{Scheme: t.Scheme, Address: t.Address, HostHeader: t.HostHeader}
}

// DispatchAuthorization is the verified, short-lived preview_launch claim
// projection. The HTTP boundary must construct it only after signature,
// expiry, scope, revocation, and single-use replay validation.
type DispatchAuthorization struct {
	AccountID          string
	ActorID            string
	MachineID          string
	OwnerSessionID     string
	OwnerSessionKind   string
	PreviewID          string
	OperationID        string
	ExpectedGeneration int64
	IdempotencyKey     string
	RequestID          string
	CorrelationID      string
	RequestHash        string
	ExpiresAt          time.Time
}

// DispatchCarrierResolver attaches the exact already-created preview lease to
// an authenticated edge carrier. It must not allocate another lease or URL.
type DispatchCarrierResolver interface {
	ResolvePreviewCarrier(context.Context, DispatchRequest) (Carrier, error)
}

// DispatchReadinessObserver records real carrier and origin readiness using
// the current lease generation. The returned lease must be the server's new
// canonical projection and strong ETag.
type DispatchReadinessObserver interface {
	ObservePreviewReadiness(context.Context, DispatchReadiness, Lease, int64) (Lease, error)
	// ObservePreviewOrigin reports that the local app became unreachable (up == false) or
	// reachable again, for a preview that was already ready.
	ObservePreviewOrigin(context.Context, DispatchReadiness, Lease, bool) (Lease, error)
}

// DispatchReadiness carries the stable operation and trace bindings required
// to sign and idempotently replay the machine readiness observation. It has no
// reusable credential material.
type DispatchReadiness struct {
	Mutate         LeaseMutation
	OperationID    string
	IdempotencyKey string
	RequestID      string
	CorrelationID  string
}

// DispatchOwnerSessions returns the lifetime of the selected machine session.
// Closing the browser is unrelated; closing this channel means the machine no
// longer owns the foreground preview and must trigger lease cleanup.
type DispatchOwnerSessions interface {
	OwnerSessionDone(accountID, machineID, ownerSessionID, ownerSessionKind string) (<-chan struct{}, error)
}

// DispatchOwnerSessionTargetValidator is an optional stronger boundary used
// by hostd-minted local owner leases. It binds the local lease to the exact
// target before a delayed server dispatch can start forwarding traffic.
type DispatchOwnerSessionTargetValidator interface {
	OwnerSessionDoneForTarget(accountID, machineID, ownerSessionID, ownerSessionKind string, target LeaseTarget) (<-chan struct{}, error)
}

// DispatchOwnerSessionReleaser is optional. A runtime owner registry may use
// it to release one reference when a foreground preview ends while keeping a
// shared owner_session_id alive for other concurrent previews.
type DispatchOwnerSessionReleaser interface {
	ReleaseOwnerSession(accountID, machineID, ownerSessionID string) error
}

type DispatchManagerConfig struct {
	MachineID              string
	InstallationGeneration int64
	BootID                 string
	Leases                 LeaseClient
	Carriers               DispatchCarrierResolver
	Readiness              DispatchReadinessObserver
	Owners                 DispatchOwnerSessions
	Sessions               *SessionManager
	Now                    func() time.Time
	RunContext             context.Context
	LazyIdleTimeout        time.Duration
	LazyMaxStreamLifetime  time.Duration
	// Background lets previews owned by a background local lease outlive a
	// restart of this host runtime. Nil keeps every preview tied to the process.
	Background *BackgroundResume
	// Changed wakes when a preview of this machine changed on the server (its access mode); every running preview then
	// renews at once instead of at its next interval. Nil waits for the interval.
	Changed <-chan struct{}
}

// DispatchManager owns dashboard-created previews in memory for the lifetime
// of the stable host runtime. Only background previews are written down (see
// BackgroundResume) so a restart resumes them; a reboot never restores one.
type DispatchManager struct {
	config DispatchManagerConfig
	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	operations map[string]dispatchOperation
	closed     bool
	inflight   sync.WaitGroup
}

type dispatchOperation struct {
	hash    string
	session *Session
	expires time.Time
	state   string
}

// ValidateNativePrivateTarget resolves only a currently ready, private
// foreground preview. The in-memory session is the authoritative owner; a
// stopped or replaced session cannot be revived by an unexpired grant.
func (m *DispatchManager) ValidateNativePrivateTarget(binding nativeprivate.Binding) error {
	if m == nil || binding.ValidateShape() != nil || binding.ResourceKind != "preview" || binding.OwnerEndpointID != m.config.MachineID || binding.ResourceID != binding.RouteID || binding.ResourceGeneration != binding.RouteGeneration || binding.RouteGeneration != binding.TargetGeneration {
		return ErrDispatchUnavailable
	}
	for _, session := range m.sessions() {
		select {
		case <-session.done:
			continue
		default:
		}
		lease := session.currentLease()
		// The binding authorizes an origin address; the Host header the origin is sent is not part of that authority.
		if lease.ID == binding.ResourceID && lease.Generation > 0 && uint64(lease.Generation) == binding.ResourceGeneration && lease.AccessMode == "private" && lease.Target.Scheme == binding.TargetScheme && lease.Target.Address == binding.TargetAddress && lease.LeaseDeadline.After(m.config.Now()) {
			return nil
		}
	}
	return ErrDispatchUnavailable
}

func NewDispatchManager(config DispatchManagerConfig) (*DispatchManager, error) {
	config.MachineID = strings.TrimSpace(config.MachineID)
	if config.MachineID == "" || config.Leases == nil || config.Carriers == nil || config.Readiness == nil || config.Owners == nil {
		return nil, ErrDispatchInvalid
	}
	if config.Sessions == nil {
		config.Sessions = NewSessionManager()
	}
	if config.LazyIdleTimeout == 0 {
		config.LazyIdleTimeout = LazyIdleTimeout
	}
	if config.LazyMaxStreamLifetime == 0 {
		config.LazyMaxStreamLifetime = LazyMaxStreamLifetime
	}
	if config.LazyIdleTimeout <= 0 || config.LazyMaxStreamLifetime <= 0 || config.LazyMaxStreamLifetime > LazyMaxStreamLifetime {
		return nil, ErrDispatchInvalid
	}
	if config.Now == nil {
		config.Now = func() time.Time { return serverclock.Now().UTC() }
	}
	parent := config.RunContext
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	manager := &DispatchManager{config: config, ctx: ctx, cancel: cancel, operations: make(map[string]dispatchOperation)}
	if config.Changed != nil {
		go manager.renewOnChange()
	}
	return manager, nil
}

func (m *DispatchManager) renewOnChange() {
	defer safego.Report()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.config.Changed:
		}
		for _, session := range m.sessions() {
			session.renewSoon()
		}
	}
}

func (m *DispatchManager) sessions() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	sessions := make([]*Session, 0, len(m.operations))
	for _, operation := range m.operations {
		if operation.session != nil {
			sessions = append(sessions, operation.session)
		}
	}
	return sessions
}

// Dispatch validates and accepts one server-created lease. It returns before
// readiness; the wrapped carrier records readiness asynchronously and only
// then lets Session publish the lease as ready.
func (m *DispatchManager) Dispatch(ctx context.Context, authorization DispatchAuthorization, request DispatchRequest) (DispatchOutcome, error) {
	return m.dispatch(ctx, authorization, request, nil)
}

func (m *DispatchManager) dispatch(ctx context.Context, authorization DispatchAuthorization, request DispatchRequest, resumed *BackgroundRecord) (DispatchOutcome, error) {
	if m == nil || ctx == nil {
		return DispatchOutcome{}, ErrDispatchInvalid
	}
	hash, err := request.Validate(m.config.MachineID, m.config.Now())
	if err != nil {
		return DispatchOutcome{}, err
	}
	if err := authorization.validate(request, m.config.Now()); err != nil {
		return DispatchOutcome{}, err
	}
	lease := request.Lease()
	lazy := request.Lazy != nil
	var lazyDeadline time.Time
	if request.Lazy != nil {
		if request.AccessMode != "private" && request.AccessMode != "team" || request.Lazy.InstallationGeneration != m.config.InstallationGeneration || request.Lazy.BootID != m.config.BootID {
			return DispatchOutcome{}, ErrDispatchInvalid
		}
		lazyDeadline = request.CreatedAt.UTC().Add(LazyAbsoluteLifetime)
		if request.LeaseDeadline.Before(lazyDeadline) {
			lazyDeadline = request.LeaseDeadline.UTC()
		}
		if request.UserDeadline != nil && request.UserDeadline.Before(lazyDeadline) {
			lazyDeadline = request.UserDeadline.UTC()
		}
	}
	baseSessionConfig := SessionConfig{
		LeaseClient:    m.config.Leases,
		OwnerMachineID: lease.OwnerMachineID,
		OwnerSessionID: lease.OwnerSessionID, OwnerSessionKind: lease.OwnerSessionKind,
		Target:             lease.Target,
		AccessMode:         lease.AccessMode,
		UserDeadline:       lease.UserDeadline,
		DisableParentWatch: true,
		Now:                m.config.Now,
		RenewInterval:      renewIntervalFor(lease.OwnerSessionKind, lease.UserDeadline),
	}
	if err := validateSessionLease(lease, baseSessionConfig, m.config.Now()); err != nil {
		return DispatchOutcome{}, err
	}

	m.mu.Lock()
	m.purgeExpiredLocked(m.config.Now())
	if m.closed {
		m.mu.Unlock()
		return DispatchOutcome{}, ErrSessionManagerStopped
	}
	if existing, ok := m.operations[request.OperationID]; ok {
		m.mu.Unlock()
		if existing.hash != hash {
			return DispatchOutcome{}, ErrDispatchConflict
		}
		return dispatchOutcome(request, existing), nil
	}
	// Reserve before resolving the carrier so concurrent identical deliveries
	// cannot start two foreground sessions. Failure removes the reservation.
	m.operations[request.OperationID] = dispatchOperation{hash: hash, expires: request.LeaseDeadline.UTC(), state: "accepted"}
	m.inflight.Add(1)
	m.mu.Unlock()
	defer m.inflight.Done()

	resolveCtx, cancelResolve := context.WithCancel(m.ctx)
	stopResolve := context.AfterFunc(ctx, cancelResolve)
	carrier, err := m.config.Carriers.ResolvePreviewCarrier(resolveCtx, request)
	stopResolve()
	cancelResolve()
	if err != nil || carrier == nil {
		m.releaseReservation(request.OperationID, hash)
		return DispatchOutcome{}, errors.Join(ErrDispatchUnavailable, err)
	}
	var lazyLifecycle *LazyLifecycle
	if lazy {
		lazyLifecycle = newLazyLifecycle(m.ctx, m.config.Now, m.config.LazyIdleTimeout, m.config.LazyMaxStreamLifetime, lazyDeadline)
		lease.LazyLifecycle = lazyLifecycle
	}
	var ownerDone <-chan struct{}
	if lazy {
		ownerDone = lazyLifecycle.Done()
	} else if targetValidator, ok := m.config.Owners.(DispatchOwnerSessionTargetValidator); ok {
		ownerDone, err = targetValidator.OwnerSessionDoneForTarget(request.AccountID, request.OwnerMachineID, request.OwnerSessionID, request.OwnerSessionKind, leaseTarget(request.Target))
	} else if request.OwnerSessionKind == OwnerSessionLocalLease {
		err = ErrOwnerSessionBinding
	} else {
		ownerDone, err = m.config.Owners.OwnerSessionDone(request.AccountID, request.OwnerMachineID, request.OwnerSessionID, request.OwnerSessionKind)
	}
	if err != nil || ownerDone == nil {
		m.releaseReservation(request.OperationID, hash)
		lazyLifecycle.Stop()
		closeCtx, cancel := context.WithTimeout(context.Background(), PreviewLeaseDefaultShutdown)
		_ = carrier.Close(closeCtx)
		cancel()
		return DispatchOutcome{}, errors.Join(ErrDispatchInvalid, err)
	}
	wrapped := &readinessCarrier{
		inner: carrier, observer: m.config.Readiness, admitted: lease,
		readiness: DispatchReadiness{OperationID: request.OperationID, IdempotencyKey: request.IdempotencyKey, RequestID: request.RequestID, CorrelationID: request.CorrelationID},
	}
	baseSessionConfig.Carrier = wrapped
	baseSessionConfig.OwnerDone = ownerDone
	session, err := StartExisting(m.ctx, baseSessionConfig, lease)
	record, background := m.resumeRecord(request, resumed)
	background = background && err == nil
	if background {
		session.survivesRestart.Store(true)
	}
	if err != nil {
		m.releaseReservation(request.OperationID, hash)
		lazyLifecycle.Stop()
		if !lazy {
			m.releaseOwnerSession(request.AccountID, request.OwnerMachineID, request.OwnerSessionID)
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), PreviewLeaseDefaultShutdown)
		_ = carrier.Close(closeCtx)
		cancel()
		return DispatchOutcome{}, err
	}
	if err := m.config.Sessions.Track(session); err != nil {
		m.releaseReservation(request.OperationID, hash)
		lazyLifecycle.Stop()
		if !lazy {
			m.releaseOwnerSession(request.AccountID, request.OwnerMachineID, request.OwnerSessionID)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), PreviewLeaseDefaultShutdown)
		_ = session.Stop(stopCtx)
		cancel()
		return DispatchOutcome{}, err
	}

	m.mu.Lock()
	current, ok := m.operations[request.OperationID]
	if !ok || current.hash != hash || m.closed {
		m.mu.Unlock()
		lazyLifecycle.Stop()
		if !lazy {
			m.releaseOwnerSession(request.AccountID, request.OwnerMachineID, request.OwnerSessionID)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), PreviewLeaseDefaultShutdown)
		_ = session.Stop(stopCtx)
		cancel()
		return DispatchOutcome{}, ErrSessionManagerStopped
	}
	current.session = session
	m.operations[request.OperationID] = current
	m.mu.Unlock()
	if background {
		m.rememberBackground(record)
	}
	go m.observeSession(request.OperationID, hash, session, !lazy)
	return dispatchOutcome(request, current), nil
}

func (m *DispatchManager) releaseReservation(operationID, hash string) {
	m.mu.Lock()
	if current, ok := m.operations[operationID]; ok && current.hash == hash && current.session == nil {
		delete(m.operations, operationID)
	}
	m.mu.Unlock()
}

func dispatchOutcome(request DispatchRequest, operation dispatchOperation) DispatchOutcome {
	state := operation.state
	if state == "" {
		state = "accepted"
	}
	generation := request.ExpectedGeneration
	if operation.session != nil {
		operation.session.mu.RLock()
		if operation.session.readySet {
			state = "ready"
			generation = operation.session.ready.Generation
		}
		operation.session.mu.RUnlock()
	}
	return DispatchOutcome{Schema: PreviewTunnelSchemaV1, Kind: PreviewDispatchKind, PreviewID: request.PreviewID, OperationID: request.OperationID, State: state, Generation: generation}
}

func (m *DispatchManager) observeSession(operationID, hash string, session *Session, releaseOwner bool) {
	defer safego.Report()
	<-session.done
	session.mu.RLock()
	ready := session.readySet
	failure := session.result
	session.mu.RUnlock()
	if !ready || failure != nil {
		code := previewDispatchFailureCode(failure)
		state := "pending"
		if ready {
			state = "ready"
		}
		slog.Warn("preview dispatch ended", "code", code, "state", state)
		fields := map[string]string{"reason": code, "state": state}
		if readinessRetriesExhausted(failure) {
			fields["retry_class"] = "readiness_generation_race_exhausted"
		}
		if _, status := readinessFailureDiagnostic(failure); status != 0 {
			fields["http_status"] = strconv.Itoa(status)
		}
		if recorder := diagnostics.FromContext(session.ctx); recorder != nil {
			_ = recorder.RecordWithSupportReference("preview", "preview_dispatch_failed", "warning", supportref.FromContext(session.ctx), fields)
		}
	}
	lease := session.currentLease()
	if releaseOwner {
		m.releaseOwnerSession(lease.AccountID, lease.OwnerMachineID, lease.OwnerSessionID)
	}
	if session.survivesRestart.Load() && !session.leaseOutlivesSession() {
		m.forgetBackground(operationID)
	}
	m.mu.Lock()
	if current, ok := m.operations[operationID]; ok && current.hash == hash && current.session == session {
		current.session = nil
		current.state = "failed"
		m.operations[operationID] = current
	}
	m.mu.Unlock()
}

func previewDispatchFailureCode(err error) string {
	if reason, _ := readinessFailureDiagnostic(err); reason != "" {
		return reason
	}
	if err == nil {
		return "owner_or_runtime_closed"
	}
	nodes, valid := machineAttachmentDialErrorTree(err)
	if !valid {
		return "preview_dispatch_failed"
	}
	fault := errorreport.ProjectFault(context.Background(), "paperboat-daemon", "preview_attachment", "peer_connect", "transport_failed", err)
	switch fault.Cause {
	case "context_canceled":
		return "canceled"
	case "deadline_exceeded", "network_timeout":
		return "timeout"
	case "connection_refused", "connection_reset", "broken_pipe", "network_unreachable", "address_in_use", "invalid_argument", "resource_exhausted", "dns_failure", "connection_closed", "end_of_stream", "truncated_stream", "not_found", "permission_denied", "conflict", "rate_limited", "service_unavailable", "upstream_failure", "system_error":
		return fault.Cause
	}
	if fault.Code != "transport_failed" && fault.Code != "internal_failure" {
		return fault.Code
	}
	if attachmentDispatchExpectedOnly(nodes) {
		switch {
		case attachmentDispatchContains(nodes, ErrAttachmentBinding), attachmentDispatchContains(nodes, ErrMachineAttachmentSessionInvalid):
			return "attachment_binding_invalid"
		case attachmentDispatchContains(nodes, ErrPreviewEndpointsNotServed), attachmentDispatchContains(nodes, ErrMachineAttachmentSessionUnavailable):
			return "attachment_carrier_unavailable"
		case attachmentDispatchContains(nodes, ErrDataCarrierPreviewOrigin):
			return "origin_unavailable"
		case attachmentDispatchContains(nodes, ErrLeaseExpired):
			return "lease_expired"
		}
	}
	return "preview_dispatch_failed"
}

func attachmentDispatchContains(nodes []machineAttachmentDialErrorNode, target error) bool {
	for _, node := range nodes {
		if machineAttachmentDialErrorEqual(node.err, target) {
			return true
		}
	}
	return false
}

func attachmentDispatchExpectedOnly(nodes []machineAttachmentDialErrorNode) bool {
	expected := [...]error{
		ErrAttachmentBinding,
		ErrMachineAttachmentSessionInvalid,
		ErrPreviewEndpointsNotServed,
		ErrMachineAttachmentSessionUnavailable,
		ErrDataCarrierPreviewOrigin,
		ErrLeaseExpired,
	}
	for _, node := range nodes {
		if node.hasChildren || machineAttachmentDialErrorEqual(node.err, context.Canceled) {
			continue
		}
		expectedLeaf := false
		for _, target := range expected {
			if machineAttachmentDialErrorEqual(node.err, target) {
				expectedLeaf = true
				break
			}
		}
		if !expectedLeaf {
			return false
		}
	}
	return len(nodes) > 0
}

func (m *DispatchManager) releaseOwnerSession(accountID, machineID, ownerSessionID string) {
	releaser, ok := m.config.Owners.(DispatchOwnerSessionReleaser)
	if !ok || releaser == nil {
		return
	}
	_ = releaser.ReleaseOwnerSession(accountID, machineID, ownerSessionID)
}

func (m *DispatchManager) purgeExpiredLocked(now time.Time) {
	for operationID, operation := range m.operations {
		if !operation.expires.After(now.UTC()) && operation.session == nil {
			delete(m.operations, operationID)
		}
	}
}

func (m *DispatchManager) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.operations = make(map[string]dispatchOperation)
	m.mu.Unlock()
	m.cancel()
	sessionErr := m.config.Sessions.Shutdown(ctx)
	waited := make(chan struct{})
	go func() {
		m.inflight.Wait()
		close(waited)
	}()
	select {
	case <-waited:
		return sessionErr
	case <-ctx.Done():
		return errors.Join(sessionErr, ctx.Err())
	}
}

func (a DispatchAuthorization) validate(request DispatchRequest, now time.Time) error {
	if a.ExpiresAt.IsZero() || !a.ExpiresAt.After(now.UTC()) || a.AccountID != request.AccountID || a.ActorID != request.ActorID || a.MachineID != request.OwnerMachineID || a.OwnerSessionID != request.OwnerSessionID || a.OwnerSessionKind != request.OwnerSessionKind || a.PreviewID != request.PreviewID || a.OperationID != request.OperationID || a.ExpectedGeneration != request.ExpectedGeneration || a.IdempotencyKey != request.IdempotencyKey || a.RequestID != request.RequestID || a.CorrelationID != request.CorrelationID || a.RequestHash != request.RequestHash {
		return fmt.Errorf("%w: verified authorization does not match request", ErrDispatchInvalid)
	}
	return nil
}

func (r DispatchRequest) Validate(machineID string, now time.Time) (string, error) {
	canonical, err := r.canonicalHashInput(machineID, now)
	if err != nil {
		return "", err
	}
	want := previewdispatch.HashOf(canonical)
	if r.RequestHash != want {
		return "", fmt.Errorf("%w: request hash mismatch", ErrDispatchInvalid)
	}
	return want, nil
}

// ComputeRequestHash is shared by trusted dispatch senders and tests. It does
// not include RequestHash itself and uses a fixed struct for stable field order.
func (r DispatchRequest) ComputeRequestHash() (string, error) {
	canonical, err := r.canonicalHashInput(r.OwnerMachineID, time.Time{})
	if err != nil {
		return "", err
	}
	return previewdispatch.HashOf(canonical), nil
}

func (r DispatchRequest) canonicalHashInput(machineID string, now time.Time) ([]byte, error) {
	r.Request = previewdispatch.Normalize(r.Request)
	if r.Lazy != nil && !validLazyBinding(*r.Lazy) {
		return nil, ErrDispatchInvalid
	}
	if r.Schema != PreviewTunnelSchemaV1 || r.Kind != PreviewDispatchKind || !validLeaseID(r.PreviewID) || !validLeaseID(r.OperationID) || !validLeaseID(r.AccountID) || !validLeaseID(r.ActorID) || r.OwnerMachineID != strings.TrimSpace(machineID) || !validLeaseID(r.OwnerSessionID) || !validOwnerSessionKind(r.OwnerSessionKind) || (r.OwnerSessionKind == OwnerSessionLazyRuntime) != (r.Lazy != nil) || r.ExpectedGeneration < 1 {
		return nil, ErrDispatchInvalid
	}
	if !validDispatchTrace(r.IdempotencyKey, 1, 256) || !validDispatchTrace(r.RequestID, 3, 128) || !validDispatchTrace(r.CorrelationID, 3, 128) {
		return nil, ErrDispatchInvalid
	}
	if err := validateLeaseTarget(leaseTarget(r.Target)); err != nil || r.AccessMode != "public" && r.AccessMode != "private" && r.AccessMode != "team" {
		return nil, ErrDispatchInvalid
	}
	if r.LeaseDeadline.IsZero() || !now.IsZero() && !r.LeaseDeadline.After(now.UTC()) || r.UserDeadline != nil && (r.UserDeadline.IsZero() || !now.IsZero() && !r.UserDeadline.After(now.UTC())) {
		return nil, ErrDispatchInvalid
	}
	if !validActiveLeaseState(r.State) || !validAllocationState(r.AllocationState) || !validEdgeState(r.EdgeState) || !validOriginState(r.OriginState) || r.CreatedAt.IsZero() || r.LastRenewedAt.IsZero() {
		return nil, ErrDispatchInvalid
	}
	lease := r.Lease()
	if generation := leaseGenerationForID(lease.ID, lease.ETag); generation != r.ExpectedGeneration {
		return nil, fmt.Errorf("%w: lease ETag generation mismatch", ErrDispatchInvalid)
	}
	return previewdispatch.MarshalHashInput(r.Request)
}

func validDispatchTrace(value string, minimum, maximum int) bool {
	if len(value) < minimum || len(value) > maximum {
		return false
	}
	for _, char := range value {
		if char < 0x21 || char > 0x7e {
			return false
		}
	}
	return true
}

func utcTimePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	result := value.UTC()
	return &result
}

func (r DispatchRequest) Lease() Lease {
	endpointState := "ready"
	if strings.TrimSpace(r.Endpoint) == "" {
		endpointState = "custom_domain_not_ready"
	}
	return Lease{
		Schema: PreviewTunnelSchemaV1, Kind: PreviewLeaseKind, ID: r.PreviewID,
		AccountID: r.AccountID, ActorID: r.ActorID, OwnerMachineID: r.OwnerMachineID, OwnerSessionID: r.OwnerSessionID, OwnerSessionKind: r.OwnerSessionKind,
		Target: leaseTarget(r.Target), AccessMode: r.AccessMode, Persistent: false, Endpoint: r.Endpoint, EndpointState: endpointState,
		LeaseDeadline: r.LeaseDeadline.UTC(), UserDeadline: utcTimePointer(r.UserDeadline), State: r.State,
		AllocationState: r.AllocationState, EdgeState: r.EdgeState, OriginState: r.OriginState, CreatedAt: r.CreatedAt.UTC(),
		LastRenewedAt: r.LastRenewedAt.UTC(), CreateOperationID: r.OperationID, ETag: r.LeaseETag, Generation: r.ExpectedGeneration,
		LazyLifecycle: nil,
	}
}

type readinessCarrier struct {
	inner     Carrier
	observer  DispatchReadinessObserver
	admitted  Lease
	readiness DispatchReadiness
}

func (c *readinessCarrier) Run(ctx context.Context, lease Lease, ready func(Lease) error) error {
	return c.RunWithLease(ctx, func() Lease { return lease }, nil, ready)
}

// reportOrigin sends one origin change for the admitted lease through the canonical lease
// mutation. The server binds a machine's readiness report to the lease's create operation, so the
// report carries that operation; only its request ID is new.
func (c *readinessCarrier) reportOrigin(ctx context.Context, currentLease func() Lease, mutate LeaseMutation, up bool) error {
	request, err := newDispatchOperationID()
	if err != nil {
		return err
	}
	metadata := c.readiness
	metadata.Mutate = mutate
	metadata.RequestID = "request_" + strings.TrimPrefix(request, "operation_")
	_, err = c.observer.ObservePreviewOrigin(ctx, metadata, currentLease(), up)
	return err
}

func newDispatchOperationID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "operation_" + id.String(), nil
}

func (c *readinessCarrier) RunWithLease(ctx context.Context, currentLease func() Lease, mutate LeaseMutation, ready func(Lease) error) error {
	reporter := &originReporter{send: func(sendCtx context.Context, up bool) error {
		return c.reportOrigin(sendCtx, currentLease, mutate, up)
	}}
	unregister := previewOriginReports.register(c.admitted.ID, func(event originhealth.Event) { go reporter.handle(ctx, event) })
	defer unregister()
	markReady := func(observed Lease) error {
		// The carrier proves the attachment and origin are ready. Its public
		// URL can be the projection captured before DNS and certificate issuance.
		if !sameLeaseIdentity(c.admitted, observed) || observed.Generation < c.admitted.Generation || leaseGenerationForID(observed.ID, observed.ETag) != observed.Generation || observed.State != "ready" || observed.AllocationState != "ready" || observed.EdgeState != "ready" || observed.OriginState != "ready" {
			return readinessFailed("", "carrier_projection", 0, ErrDispatchInvalid, nil)
		}
		var lastFailure error
		for attempt := 0; attempt < 4; attempt++ {
			current := currentLease()
			if !sameLeaseIdentity(c.admitted, current) {
				return readinessFailed("", "carrier_identity", 0, ErrDispatchInvalid, nil)
			}
			expected := current.Generation
			if expected < 1 {
				expected = leaseGenerationForID(current.ID, current.ETag)
			}
			if observed.Generation > expected {
				return readinessFailed("", "carrier_generation", 0, ErrDispatchInvalid, nil)
			}
			candidate := current
			candidate.State, candidate.AllocationState, candidate.EdgeState, candidate.OriginState = "ready", "ready", "ready", "ready"
			metadata := c.readiness
			metadata.Mutate = mutate
			updated, err := c.observer.ObservePreviewReadiness(ctx, metadata, candidate, expected)
			if err != nil {
				lastFailure = err
				latest := currentLease()
				latestGeneration := latest.Generation
				if latestGeneration < 1 {
					latestGeneration = leaseGenerationForID(latest.ID, latest.ETag)
				}
				if latestGeneration > expected {
					continue
				}
				return err
			}
			if err := validateReadyLeaseMutation(candidate, updated, expected); err != nil {
				return readinessFailed("", "publish_validation", 0, ErrDispatchInvalid, err)
			}
			updated.CreateOperationID = c.admitted.CreateOperationID
			return readinessOwnerFailed("owner_mark_ready", ready(updated))
		}
		return &readinessRetryError{cause: lastFailure}
	}
	if current, ok := c.inner.(interface {
		RunWithLease(context.Context, func() Lease, LeaseMutation, func(Lease) error) error
	}); ok {
		return current.RunWithLease(ctx, currentLease, mutate, markReady)
	}
	return c.inner.Run(ctx, currentLease(), markReady)
}

func (c *readinessCarrier) Close(ctx context.Context) error { return c.inner.Close(ctx) }

func validateReadyLeaseMutation(expected, updated Lease, previousGeneration int64) error {
	if !isReadyLease(updated) || !sameLeaseIdentity(expected, updated) || updated.Generation <= previousGeneration || leaseGenerationForID(updated.ID, updated.ETag) != updated.Generation {
		return ErrDispatchInvalid
	}
	return nil
}

func isReadyLease(lease Lease) bool {
	return lease.State == "ready" && lease.AllocationState == "ready" && lease.EdgeState == "ready" && lease.OriginState == "ready" && lease.EndpointState == "ready" && validPreviewHTTPSURL(lease.Endpoint)
}

// isPublishedLease is a lease whose public URL is live: ready, or ready except that the owner
// reported its app down (origin_unavailable). Like ngrok, cloudflared and Tailscale serve, a dead
// local app does not hold the URL back: visitors see "App not responding" until it starts, and
// the CLI says so. Waiting for the origin instead raced the owner's down report, so a preview
// whose app was not answering hung until the readiness timeout (hang-r2 2026-11-30).
func isPublishedLease(lease Lease) bool {
	if isReadyLease(lease) {
		return true
	}
	return lease.State == "origin_unavailable" && lease.AllocationState == "ready" && lease.EdgeState == "ready" && (lease.OriginState == "unavailable" || lease.OriginState == "down") && lease.EndpointState == "ready" && validPreviewHTTPSURL(lease.Endpoint)
}

// sameLeaseIdentity ignores the access mode (its owner may change who can open a running preview) and, once right was
// made permanent, the time limit it lost.
func sameLeaseIdentity(left, right Lease) bool {
	return right.Schema == left.Schema && right.Kind == left.Kind && right.ID == left.ID && right.AccountID == left.AccountID && right.ActorID == left.ActorID && right.OwnerMachineID == left.OwnerMachineID && right.OwnerSessionID == left.OwnerSessionID && right.OwnerSessionKind == left.OwnerSessionKind && right.Target == left.Target && right.Persistent == left.Persistent && right.CreatedAt.Equal(left.CreatedAt) && (right.TunnelID != "" || equalOptionalTime(right.UserDeadline, left.UserDeadline))
}

func equalOptionalTime(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}
