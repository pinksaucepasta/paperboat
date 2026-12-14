package telemetry

import (
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/health"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"

	"github.com/google/uuid"
)

// Producer is the server-owned facade for telemetry emitted by adapters. It
// deliberately accepts only finite enums and opaque identities. Provider
// responses, URLs, host names, headers, request bodies and errors never enter
// a producer record.
//
// The sinks are optional so a producer can be composed into an application in
// stages. A nil sink makes the corresponding operation a no-op while keeping
// the input validation and event construction policy identical.
type Producer struct {
	Metrics         *sharedmetrics.Metrics
	Events          *sharedtelemetry.EventLog
	EventLog        *sharedtelemetry.EventLog
	Health          *health.HealthTracker
	LifecycleEvents *LifecycleEventLog
	LifecycleLog    *LifecycleLog
	Now             func() time.Time
	Clock           func() time.Time

	healthMu    sync.Mutex
	ownedEvents bool
}

type ProducerOptions struct {
	Metrics         *sharedmetrics.Metrics
	Events          *sharedtelemetry.EventLog
	Health          *health.HealthTracker
	LifecycleEvents *LifecycleEventLog
	LifecycleLog    *LifecycleLog
	Now             func() time.Time
}

func (p *Producer) now() time.Time {
	if p == nil {
		return safe.NormalizeTime(time.Now())
	}
	clock := p.Now
	if clock == nil {
		clock = p.Clock
	}
	if clock == nil {
		clock = time.Now
	}
	return safe.NormalizeTime(clock())
}

// ProducerIdentity carries only fields that are already opaque and safe to
// correlate. Resource and operation values are used for the richer lifecycle
// stream only when all required lifecycle identities are present.
type ProducerIdentity struct {
	RequestID     string
	CorrelationID string
	ResourceKind  string
	ResourceID    string
	OperationKind string
	OperationID   string
	ActorType     string
	ActorID       string
	IDs           sharedtelemetry.SafeIDs
}

func (p *Producer) eventIdentity(identity ProducerIdentity) (string, sharedtelemetry.SafeIDs) {
	correlationID := identity.CorrelationID
	if !safe.CorrelationID(correlationID) {
		correlationID = "correlation_" + uuid.NewString()
	}
	ids := safeProducerIDs(identity.IDs)
	if sharedtelemetry.ValidOptionalLogIdentity(identity.RequestID, "request_", "req_") {
		ids.RequestID = ""
	}
	return correlationID, ids
}

func safeProducerIDs(ids sharedtelemetry.SafeIDs) sharedtelemetry.SafeIDs {
	if !optionalSafeID(ids.AccountID, "account_") {
		ids.AccountID = ""
	}
	if !optionalSafeID(ids.ActorID, "actor_") {
		ids.ActorID = ""
	}
	if !optionalSafeID(ids.TunnelID, "tunnel_") {
		ids.TunnelID = ""
	}
	if !optionalSafeID(ids.RouteID, "route_") {
		ids.RouteID = ""
	}
	if !optionalSafeID(ids.ConnectorID, "connector_") {
		ids.ConnectorID = ""
	}
	if !optionalSafeID(ids.DomainID, "domain_") {
		ids.DomainID = ""
	}
	if !optionalSafeID(ids.CertificateID, "certificate_") {
		ids.CertificateID = ""
	}
	if !optionalSafeID(ids.AssignmentID, "assignment_") {
		ids.AssignmentID = ""
	}
	if !optionalSafeID(ids.HostID, "host_") {
		ids.HostID = ""
	}
	if !optionalSafeID(ids.MachineID, "machine_") {
		ids.MachineID = ""
	}
	if !optionalSafeID(ids.SessionID, "session_", "carrier_") {
		ids.SessionID = ""
	}
	if !optionalSafeID(ids.OperationID, "operation_", "op_") {
		ids.OperationID = ""
	}
	if !optionalSafeID(ids.RequestID, "request_", "req_") {
		ids.RequestID = ""
	}
	if !optionalSafeID(ids.EdgeNodeID, "edge_") {
		ids.EdgeNodeID = ""
	}
	return ids
}

func (p *Producer) recordEvent(identity ProducerIdentity, name, code string, outcome sharedtelemetry.EventOutcome, severity sharedtelemetry.EventSeverity, message string, retry health.RetryDecision, nextRetryAt time.Time) error {
	return p.recordEventWithGenerations(identity, name, code, outcome, severity, message, retry, nextRetryAt, sharedtelemetry.Generations{})
}

func (p *Producer) recordEventWithGenerations(identity ProducerIdentity, name, code string, outcome sharedtelemetry.EventOutcome, severity sharedtelemetry.EventSeverity, message string, retry health.RetryDecision, nextRetryAt time.Time, generations sharedtelemetry.Generations) error {
	if p == nil {
		return nil
	}
	if retry == "" {
		retry = health.RetryNone
	}
	if retry == health.RetryScheduled && nextRetryAt.IsZero() {
		nextRetryAt = p.now().Add(time.Minute)
	}
	correlationID, ids := p.eventIdentity(identity)
	requestID := identity.RequestID
	if !sharedtelemetry.ValidOptionalLogIdentity(requestID, "request_", "req_") {
		requestID = ""
	}
	if requestID != "" {
		identity.IDs.RequestID = ""
	}
	input := sharedtelemetry.EventInput{
		At: p.now(), Severity: severity, Component: componentForEvent(identity, name), Name: name,
		Code: code, Outcome: outcome, Message: message, CorrelationID: correlationID,
		IDs: ids, Generations: generations, RequestID: requestID, Retry: retry, NextRetryAt: nextRetryAt,
	}
	if p.events() != nil {
		if _, err := p.events().Record(input); err != nil {
			return err
		}
	}
	if p.LifecycleEvents != nil {
		p.recordLifecycle(identity, name, code, outcome, severity, message, retry, nextRetryAt, correlationID, generations)
	}
	return nil
}

func componentForEvent(identity ProducerIdentity, name string) health.Dimension {
	// Event component is selected by the fixed event family, never caller text.
	switch name {
	case "dns_verification":
		return health.DimensionDNS
	case "certificate_lifecycle", "certificate_expiry":
		return health.DimensionCertificate
	case "preview_allocation", "preview_cleanup", "route_error", "route_latency":
		return health.DimensionRoute
	case "connector_session", "connector_connection", "connector_reconnect", "connector_backoff", "connector_handshake", "connector_disconnect":
		return health.DimensionEdge
	case "config_apply":
		return health.DimensionConfig
	case "service_lifecycle", "service_watchdog", "service_crash_loop":
		return health.DimensionService
	default:
		if health.ValidDimension(identityResourceDimension(identity)) {
			return identityResourceDimension(identity)
		}
		return health.DimensionService
	}
}

func identityResourceDimension(identity ProducerIdentity) health.Dimension {
	if strings.HasPrefix(identity.ResourceKind, "dns") {
		return health.DimensionDNS
	}
	if strings.HasPrefix(identity.ResourceKind, "certificate") {
		return health.DimensionCertificate
	}
	if strings.HasPrefix(identity.ResourceKind, "route") || strings.HasPrefix(identity.ResourceKind, "preview") {
		return health.DimensionRoute
	}
	if strings.HasPrefix(identity.ResourceKind, "connector") || strings.HasPrefix(identity.ResourceKind, "tunnel") {
		return health.DimensionEdge
	}
	if strings.HasPrefix(identity.ResourceKind, "config") {
		return health.DimensionConfig
	}
	return health.DimensionService
}

func (p *Producer) events() *sharedtelemetry.EventLog {
	if p == nil {
		return nil
	}
	if p.Events != nil {
		return p.Events
	}
	return p.EventLog
}

func (p *Producer) recordLifecycle(identity ProducerIdentity, name, code string, outcome sharedtelemetry.EventOutcome, severity sharedtelemetry.EventSeverity, message string, retry health.RetryDecision, nextRetryAt time.Time, correlationID string, generations sharedtelemetry.Generations) {
	if p == nil || p.LifecycleEvents == nil {
		return
	}
	requestID := identity.RequestID
	if !sharedtelemetry.ValidOptionalLogIdentity(requestID, "request_", "req_") || !safe.CorrelationID(correlationID) || !sharedtelemetry.ValidEventResourceKind(identity.ResourceKind) || !sharedtelemetry.ValidOpaqueID(identity.ResourceID) || !sharedtelemetry.ValidOptionalLogIdentity(identity.OperationID, "operation_", "op_") || identity.OperationID == "" {
		return
	}
	if identity.OperationKind != "" && !safe.StableCode(identity.OperationKind) {
		return
	}
	actorType, actorID := identity.ActorType, identity.ActorID
	if actorType != "" || actorID != "" {
		if !sharedtelemetry.ValidActorType(actorType) || !sharedtelemetry.ValidOpaqueID(actorID) {
			return
		}
	}
	_, _ = p.LifecycleEvents.Record(LifecycleEventInput{
		At: p.now(), Severity: severity, Component: componentForEvent(identity, name), EventType: lifecycleEventType(name),
		Code: code, Outcome: outcome, Message: message, RequestID: requestID, CorrelationID: correlationID,
		ResourceKind: identity.ResourceKind, ResourceID: identity.ResourceID, OperationKind: identity.OperationKind, OperationID: identity.OperationID,
		ActorType: actorType, ActorID: actorID, Generations: generations, Retry: retry, NextRetryAt: nextRetryAt,
	})
}

func lifecycleEventType(name string) string {
	switch name {
	case "dns_verification":
		return "dns.verification"
	case "certificate_lifecycle":
		return "certificate.lifecycle"
	case "certificate_expiry":
		return "certificate.expiry"
	case "preview_allocation":
		return "preview.allocation"
	case "preview_cleanup":
		return "preview.cleanup"
	case "connector_session":
		return "connector.session"
	case "connector_connection":
		return "connector.connection"
	case "connector_reconnect":
		return "connector.reconnect"
	case "connector_backoff":
		return "connector.backoff"
	case "connector_handshake":
		return "connector.handshake"
	case "connector_disconnect":
		return "connector.disconnect"
	case "config_apply":
		return "config.apply"
	case "route_error":
		return "route.error"
	case "route_latency":
		return "route.latency"
	case "service_lifecycle":
		return "service.lifecycle"
	case "service_watchdog":
		return "service.watchdog"
	case "service_crash_loop":
		return "service.crash_loop"
	default:
		return "service.lifecycle"
	}
}

func (p *Producer) updateHealth(dimension health.Dimension, status health.HealthStatus, code, summary, repair, correlationID string, retry health.RetryDecision, nextRetryAt time.Time) error {
	if p == nil || p.Health == nil {
		return nil
	}
	if retry == "" {
		retry = health.RetryNone
	}
	if retry == health.RetryScheduled && nextRetryAt.IsZero() {
		nextRetryAt = p.now().Add(time.Minute)
	}
	p.healthMu.Lock()
	before := p.Health.Snapshot()
	err := p.Health.Update(health.HealthUpdate{Dimension: dimension, Status: status, Code: code, Summary: summary, RepairAction: repair, CorrelationID: correlationID, Retry: retry, NextRetryAt: nextRetryAt})
	after := p.Health.Snapshot()
	p.healthMu.Unlock()
	if err != nil {
		return err
	}
	if p.Metrics == nil {
		return nil
	}
	stateBefore, stateAfter := before.Dimensions.Get(dimension), after.Dimensions.Get(dimension)
	if stateBefore.Status == stateAfter.Status && stateBefore.Code == stateAfter.Code {
		return nil
	}
	if err := p.Metrics.SetGauge(MetricHealthDimension, sharedmetrics.Labels{"dimension": string(dimension), "status": string(stateAfter.Status)}, 1); err != nil {
		return err
	}
	return p.Metrics.IncCounter(MetricHealthTransitions, sharedmetrics.Labels{"dimension": string(dimension), "from": string(stateBefore.Status), "to": string(stateAfter.Status)})
}

func normalizedCorrelation(identity ProducerIdentity, p *Producer) string {
	if safe.CorrelationID(identity.CorrelationID) {
		return identity.CorrelationID
	}
	return "correlation_" + uuid.NewString()
}

// DNSVerificationOutcome reports the result of DNS verification.
type DNSVerificationOutcome string

const (
	DNSVerificationSucceeded DNSVerificationOutcome = "success"
	DNSVerificationFailed    DNSVerificationOutcome = "failed"
	DNSVerificationWaiting   DNSVerificationOutcome = "waiting"
)

type DNSFailureClass string

const (
	DNSFailureNXDomain     DNSFailureClass = "nxdomain"
	DNSFailureTimeout      DNSFailureClass = "timeout"
	DNSFailureConflict     DNSFailureClass = "conflict"
	DNSFailureProvider     DNSFailureClass = "provider"
	DNSFailureUnauthorized DNSFailureClass = "unauthorized"
	DNSFailureInvalid      DNSFailureClass = "invalid"
	DNSFailureUnknown      DNSFailureClass = "unknown"
)

type DNSVerificationInput struct {
	Outcome       DNSVerificationOutcome
	FailureClass  DNSFailureClass
	Duration      time.Duration
	Retry         health.RetryDecision
	NextRetryAt   time.Time
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

// CertificateOperation identifies a certificate lifecycle operation.
type CertificateOperation string

const (
	CertificateIssue   CertificateOperation = "issue"
	CertificateRenew   CertificateOperation = "renew"
	CertificateReplace CertificateOperation = "replace"
	CertificateRevoke  CertificateOperation = "revoke"
)

type CertificateOperationOutcome string

const (
	CertificateSucceeded CertificateOperationOutcome = "success"
	CertificateFailed    CertificateOperationOutcome = "failed"
	CertificateCanceled  CertificateOperationOutcome = "canceled"
)

type CertificateLifecycleInput struct {
	Operation     CertificateOperation
	Outcome       CertificateOperationOutcome
	At            time.Time
	Retry         health.RetryDecision
	NextRetryAt   time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type CertificateExpiryHorizon string

const (
	CertificateExpired  CertificateExpiryHorizon = "expired"
	CertificateUnder1H  CertificateExpiryHorizon = "under_1h"
	CertificateUnder24H CertificateExpiryHorizon = "under_24h"
	CertificateUnder7D  CertificateExpiryHorizon = "under_7d"
	CertificateUnder14D CertificateExpiryHorizon = "under_14d"
	CertificateOver14D  CertificateExpiryHorizon = "over_14d"
)

type CertificateExpiryInput struct {
	Horizon       CertificateExpiryHorizon
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

func (p *Producer) RecordCertificateLifecycle(input CertificateLifecycleInput) error {
	operation := normalizeCertificateOperation(input.Operation)
	outcome := normalizeCertificateOutcome(input.Outcome)
	if p != nil && p.Metrics != nil {
		if err := p.Metrics.IncCounter(MetricCertificateOps, sharedmetrics.Labels{"operation": string(operation), "outcome": string(outcome)}); err != nil {
			return err
		}
	}
	identity := mergeIdentity(input.Identity, input.RequestID, input.CorrelationID, input.IDs)
	correlationID := normalizedCorrelation(identity, p)
	status, code, summary, repair, retry, next := certificateHealth(outcome, input.Retry, input.NextRetryAt, p)
	if err := p.updateHealth(health.DimensionCertificate, status, code, summary, repair, correlationID, retry, next); err != nil {
		return err
	}
	return p.recordEvent(identity, "certificate_lifecycle", code, certificateEventOutcome(outcome), certificateSeverity(outcome), certificateMessage(operation, outcome), retry, next)
}

func normalizeCertificateOperation(value CertificateOperation) CertificateOperation {
	switch value {
	case CertificateIssue, CertificateRenew, CertificateReplace, CertificateRevoke:
		return value
	default:
		return CertificateIssue
	}
}

func normalizeCertificateOutcome(value CertificateOperationOutcome) CertificateOperationOutcome {
	switch value {
	case CertificateSucceeded, CertificateFailed, CertificateCanceled:
		return value
	default:
		return CertificateFailed
	}
}

func certificateHealth(outcome CertificateOperationOutcome, retry health.RetryDecision, next time.Time, p *Producer) (health.HealthStatus, string, string, string, health.RetryDecision, time.Time) {
	switch outcome {
	case CertificateSucceeded:
		return health.StatusReady, "certificate_ready", "Certificate lifecycle operation completed.", "No action is required.", health.RetryNone, time.Time{}
	case CertificateCanceled:
		if retry == "" {
			retry = health.RetryWaitForChange
		}
		return health.StatusDegraded, "certificate_canceled", "Certificate lifecycle operation was canceled.", "Retry the certificate operation when the service is available.", retry, next
	default:
		if retry == "" {
			retry = health.RetryScheduled
		}
		if retry == health.RetryScheduled && next.IsZero() {
			next = p.now().Add(time.Minute)
		}
		return health.StatusDegraded, "certificate_operation_failed", "Certificate lifecycle operation failed.", "Inspect certificate readiness and retry the operation.", retry, next
	}
}

func certificateEventOutcome(value CertificateOperationOutcome) sharedtelemetry.EventOutcome {
	switch value {
	case CertificateSucceeded:
		return sharedtelemetry.OutcomeSuccess
	case CertificateCanceled:
		return sharedtelemetry.OutcomeCanceled
	default:
		return sharedtelemetry.OutcomeFailed
	}
}

func certificateSeverity(value CertificateOperationOutcome) sharedtelemetry.EventSeverity {
	if value == CertificateSucceeded {
		return sharedtelemetry.SeverityInfo
	}
	return sharedtelemetry.SeverityError
}

func certificateMessage(operation CertificateOperation, outcome CertificateOperationOutcome) string {
	if outcome == CertificateSucceeded {
		return "Certificate " + string(operation) + " operation completed."
	}
	if outcome == CertificateCanceled {
		return "Certificate " + string(operation) + " operation was canceled."
	}
	return "Certificate " + string(operation) + " operation failed."
}

// PreviewAllocationOutcome reports the result of preview allocation or cleanup.
type PreviewAllocationOutcome string

const (
	PreviewAllocationSucceeded PreviewAllocationOutcome = "success"
	PreviewAllocationFailed    PreviewAllocationOutcome = "failed"
	PreviewAllocationRejected  PreviewAllocationOutcome = "rejected"
	PreviewAllocationCanceled  PreviewAllocationOutcome = "canceled"
)

type PreviewAllocationInput struct {
	Outcome       PreviewAllocationOutcome
	At            time.Time
	Retry         health.RetryDecision
	NextRetryAt   time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type PreviewCleanupOutcome string

const (
	PreviewCleanupSucceeded    PreviewCleanupOutcome = "success"
	PreviewCleanupFailed       PreviewCleanupOutcome = "failed"
	PreviewCleanupAlreadyClean PreviewCleanupOutcome = "already_clean"
)

type PreviewCleanupInput struct {
	Outcome       PreviewCleanupOutcome
	At            time.Time
	Retry         health.RetryDecision
	NextRetryAt   time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

func (p *Producer) RecordPreviewCleanup(input PreviewCleanupInput) error {
	outcome := normalizePreviewCleanupOutcome(input.Outcome)
	if p != nil && p.Metrics != nil {
		if err := p.Metrics.IncCounter(MetricPreviewLeaseCleanup, sharedmetrics.Labels{"outcome": string(outcome)}); err != nil {
			return err
		}
	}
	identity := mergeIdentity(input.Identity, input.RequestID, input.CorrelationID, input.IDs)
	correlationID := normalizedCorrelation(identity, p)
	status, code, summary, repair, retry, next := previewHealth(string(outcome), input.Retry, input.NextRetryAt, p)
	if err := p.updateHealth(health.DimensionRoute, status, code, summary, repair, correlationID, retry, next); err != nil {
		return err
	}
	return p.recordEvent(identity, "preview_cleanup", code, previewEventOutcome(string(outcome)), previewSeverity(string(outcome)), previewMessage("cleanup", string(outcome)), retry, next)
}

func normalizePreviewCleanupOutcome(value PreviewCleanupOutcome) PreviewCleanupOutcome {
	switch value {
	case PreviewCleanupSucceeded, PreviewCleanupFailed, PreviewCleanupAlreadyClean:
		return value
	default:
		return PreviewCleanupFailed
	}
}

func previewHealth(outcome string, retry health.RetryDecision, next time.Time, p *Producer) (health.HealthStatus, string, string, string, health.RetryDecision, time.Time) {
	switch outcome {
	case string(PreviewAllocationSucceeded), string(PreviewCleanupAlreadyClean):
		return health.StatusReady, "route_ready", "Preview route state is healthy.", "No action is required.", health.RetryNone, time.Time{}
	case string(PreviewAllocationRejected):
		return health.StatusDegraded, "preview_allocation_rejected", "Preview allocation was rejected.", "Correct the request and retry allocation.", health.RetryNotRetryable, time.Time{}
	case string(PreviewAllocationCanceled):
		if retry == "" {
			retry = health.RetryWaitForChange
		}
		return health.StatusDegraded, "preview_allocation_canceled", "Preview allocation was canceled.", "Retry allocation when ready.", retry, next
	default:
		if retry == "" {
			retry = health.RetryScheduled
		}
		if retry == health.RetryScheduled && next.IsZero() {
			next = p.now().Add(time.Minute)
		}
		return health.StatusDegraded, "preview_operation_failed", "Preview operation failed.", "Retry the preview operation after checking service health.", retry, next
	}
}

func previewEventOutcome(outcome string) sharedtelemetry.EventOutcome {
	switch outcome {
	case string(PreviewAllocationSucceeded), string(PreviewCleanupAlreadyClean):
		return sharedtelemetry.OutcomeSuccess
	case string(PreviewAllocationRejected):
		return sharedtelemetry.OutcomeRejected
	case string(PreviewAllocationCanceled):
		return sharedtelemetry.OutcomeCanceled
	default:
		return sharedtelemetry.OutcomeFailed
	}
}

func previewSeverity(outcome string) sharedtelemetry.EventSeverity {
	if outcome == string(PreviewAllocationSucceeded) || outcome == string(PreviewCleanupSucceeded) || outcome == string(PreviewCleanupAlreadyClean) {
		return sharedtelemetry.SeverityInfo
	}
	if outcome == string(PreviewAllocationRejected) {
		return sharedtelemetry.SeverityWarn
	}
	return sharedtelemetry.SeverityError
}

func previewMessage(operation, outcome string) string {
	return "Preview " + operation + " " + outcome + "."
}

// ConnectorSessionState reports the lifecycle state of a connector session.
type ConnectorSessionState string

type ConnectorConnectionOutcome string

type ConnectorReconnectOutcome string

type ConnectorBackoffState string

type ConnectorHandshakeOutcome string

type ConnectorDisconnectReason string

// ConfigGenerationState reports whether a configuration generation is desired or applied.
type ConfigGenerationState string

const (
	ConfigGenerationDesired ConfigGenerationState = "desired"
	ConfigGenerationApplied ConfigGenerationState = "applied"
)

type ConfigApplyInput struct {
	State         ConfigGenerationState
	Generation    uint64
	At            time.Time
	Retry         health.RetryDecision
	NextRetryAt   time.Time
	Identity      ProducerIdentity
	Generations   sharedtelemetry.Generations
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type RouteErrorClass string

const (
	RouteErrorNotFound     RouteErrorClass = "not_found"
	RouteErrorConflict     RouteErrorClass = "conflict"
	RouteErrorPaused       RouteErrorClass = "paused"
	RouteErrorUnauthorized RouteErrorClass = "unauthorized"
	RouteErrorOrigin       RouteErrorClass = "origin"
	RouteErrorEdge         RouteErrorClass = "edge"
	RouteErrorInternal     RouteErrorClass = "internal"
)

type RouteErrorInput struct {
	Class         RouteErrorClass
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type RouteProtocol string

const (
	RouteProtocolHTTP      RouteProtocol = "http"
	RouteProtocolHTTPS     RouteProtocol = "https"
	RouteProtocolH2C       RouteProtocol = "h2c"
	RouteProtocolTCP       RouteProtocol = "tcp"
	RouteProtocolWebsocket RouteProtocol = "websocket"
)

type RouteLatencyInput struct {
	Protocol      RouteProtocol
	Duration      time.Duration
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

// ServiceState reports the lifecycle state of the service for service, watchdog, and crash-loop telemetry.
type ServiceState string

const (
	ServiceRunning  ServiceState = "running"
	ServiceDegraded ServiceState = "degraded"
	ServiceStopped  ServiceState = "stopped"
)

type ServiceLifecycleInput struct {
	State         ServiceState
	Uptime        time.Duration
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type ServiceRestartOutcome string

const (
	ServiceRestartSucceeded ServiceRestartOutcome = "success"
	ServiceRestartFailed    ServiceRestartOutcome = "failed"
)

type ServiceRestartInput struct {
	Outcome       ServiceRestartOutcome
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type WatchdogOutcome string

const (
	WatchdogHealthy   WatchdogOutcome = "healthy"
	WatchdogFailed    WatchdogOutcome = "failed"
	WatchdogRestarted WatchdogOutcome = "restarted"
)

type WatchdogInput struct {
	Outcome       WatchdogOutcome
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

type CrashLoopState string

const (
	CrashLoopClear    CrashLoopState = "clear"
	CrashLoopDetected CrashLoopState = "detected"
)

type CrashLoopInput struct {
	State         CrashLoopState
	At            time.Time
	Identity      ProducerIdentity
	RequestID     string
	CorrelationID string
	IDs           sharedtelemetry.SafeIDs
}

func mergeIdentity(identity ProducerIdentity, requestID, correlationID string, ids sharedtelemetry.SafeIDs) ProducerIdentity {
	if identity.RequestID == "" {
		identity.RequestID = requestID
	}
	if identity.CorrelationID == "" {
		identity.CorrelationID = correlationID
	}
	identity.IDs = mergeSafeIDs(identity.IDs, ids)
	return identity
}

func mergeSafeIDs(left, right sharedtelemetry.SafeIDs) sharedtelemetry.SafeIDs {
	if left.AccountID == "" {
		left.AccountID = right.AccountID
	}
	if left.ActorID == "" {
		left.ActorID = right.ActorID
	}
	if left.TunnelID == "" {
		left.TunnelID = right.TunnelID
	}
	if left.RouteID == "" {
		left.RouteID = right.RouteID
	}
	if left.ConnectorID == "" {
		left.ConnectorID = right.ConnectorID
	}
	if left.DomainID == "" {
		left.DomainID = right.DomainID
	}
	if left.CertificateID == "" {
		left.CertificateID = right.CertificateID
	}
	if left.AssignmentID == "" {
		left.AssignmentID = right.AssignmentID
	}
	if left.HostID == "" {
		left.HostID = right.HostID
	}
	if left.MachineID == "" {
		left.MachineID = right.MachineID
	}
	if left.SessionID == "" {
		left.SessionID = right.SessionID
	}
	if left.OperationID == "" {
		left.OperationID = right.OperationID
	}
	if left.RequestID == "" {
		left.RequestID = right.RequestID
	}
	if left.EdgeNodeID == "" {
		left.EdgeNodeID = right.EdgeNodeID
	}
	return left
}

// optionalSafeID is the control plane's producer policy: an ID it attaches to an
// event carries the prefix of its kind. The shared event only bounds and
// secret-checks IDs, because the edge and host mint others (UUIDs, tun_, rte_).
func optionalSafeID(value string, prefixes ...string) bool {
	return value == "" || safe.HasPrefix(value, prefixes...)
}
