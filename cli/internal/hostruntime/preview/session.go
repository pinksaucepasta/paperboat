package preview

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reattach"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const (
	PreviewTunnelSchemaV1            = "paperboat.preview-tunnel/v1"
	PreviewLeaseKind                 = "preview_lease"
	PreviewLeaseDefaultRenewInterval = 10 * time.Second
	// PreviewLeaseBackgroundRenewInterval: a background preview (host-owned local lease with a deadline) survives 5 minutes
	// without a renewal on the server (previewv1.DefaultBackgroundOwnerGrace), so a minute still leaves four attempts. At 10 s
	// 1,000 previews cost the server 100 renewal transactions a second and renewals fell behind: 299 of 365 previews
	// were marked owner_lost on staging (F21-168).
	PreviewLeaseBackgroundRenewInterval = time.Minute
	PreviewLeaseDefaultShutdown         = 10 * time.Second
	PreviewLeaseDefaultReconnect        = 250 * time.Millisecond
	PreviewLeaseMaxReconnect            = 5 * time.Second
	PreviewLeaseParentPoll              = 500 * time.Millisecond
)

var (
	ErrSessionInvalid       = errors.New("invalid preview session")
	ErrSessionStopped       = errors.New("preview session stopped before readiness")
	ErrLeaseLost            = errors.New("preview lease lost")
	ErrLeaseExpired         = errors.New("preview lease expired")
	ErrCarrierStopped       = errors.New("preview carrier stopped")
	ErrCarrierUnavailable   = errors.New("preview carrier unavailable")
	ErrCustomDomainRequired = errors.New("self-hosted preview requires a customer domain")
)

// LeaseTarget is the canonical v1 target. It intentionally does not reuse the
// retired host/port target used by the old preview registry.
type LeaseTarget struct {
	Scheme  string `json:"scheme"`
	Address string `json:"address"`
	// HostHeader is the Host the origin receives instead of the public host (http, https and h2c targets).
	HostHeader string `json:"host_header,omitempty"`
	// PublicHost is the preview's public name, set by the carrier for each forwarded stream (never serialized): an https origin
	// on localhost or an IP literal is sent it as TLS SNI, as Caddy and Traefik choose their site by it.
	PublicHost string `json:"-"`
	// Path is where the printed link opens (path and query of the target URL); the whole origin is shared. Never serialized.
	Path string `json:"-"`
}

// Lease is the in-memory, safe projection of a canonical preview lease. The
// endpoint is available to the carrier, but Session.URL only exposes it after
// readiness has been reported by an authenticated carrier.
type Lease struct {
	Schema           string      `json:"schema"`
	Kind             string      `json:"kind"`
	ID               string      `json:"id"`
	AccountID        string      `json:"account_id"`
	ActorID          string      `json:"actor_id"`
	OwnerMachineID   string      `json:"owner_machine_id"`
	OwnerSessionID   string      `json:"owner_session_id"`
	OwnerSessionKind string      `json:"owner_session_kind"`
	Target           LeaseTarget `json:"target"`
	AccessMode       string      `json:"access_mode"`
	Persistent       bool        `json:"persistent"`
	Endpoint         string      `json:"endpoint"`
	EndpointState    string      `json:"endpoint_state"`
	LeaseDeadline    time.Time   `json:"lease_deadline"`
	UserDeadline     *time.Time  `json:"user_deadline,omitempty"`
	State            string      `json:"state"`
	AllocationState  string      `json:"allocation_state"`
	EdgeState        string      `json:"edge_state"`
	OriginState      string      `json:"origin_state"`
	CreatedAt        time.Time   `json:"created_at"`
	LastRenewedAt    time.Time   `json:"last_renewed_at"`
	// CreateOperationID is the durable server operation that allocated this
	// lease. It is transport-only metadata used by the authenticated carrier
	// attachment path and is never serialized in a preview resource.
	CreateOperationID string `json:"-"`
	ETag              string `json:"-"`
	Generation        int64  `json:"-"`
	DomainCount       int    `json:"-"`
	// EffectiveAccess and UpgradeURL are the server's read of who a browser reaches (signin_required_free on the Free
	// plan), from the create response. Transport-only like the fields above: never on the hostd wire.
	EffectiveAccess string `json:"-"`
	UpgradeURL      string `json:"-"`
	// TunnelID is set once the preview was made permanent: it lost its time limit and serves until the edges serve that
	// tunnel; the server then ends the lease.
	TunnelID string `json:"-"`
	// LazyLifecycle is daemon-local stream and idle accounting. It is never
	// serialized or accepted from an untrusted lease response.
	LazyLifecycle *LazyLifecycle `json:"-"`
}

// LeaseRequest contains only create-time owner and target information. The
// server allocates the random endpoint and never accepts a requested hostname.
type LeaseRequest struct {
	OwnerMachineID   string
	OwnerSessionID   string
	OwnerSessionKind string
	Target           LeaseTarget
	AccessMode       string
	UserDeadline     *time.Time
	Duration         time.Duration
	IdempotencyKey   string
}

// LeaseClient owns the control-plane calls for one foreground session. Stop
// must be idempotent at the implementation boundary.
type LeaseClient interface {
	// Every method must honor ctx. Renew and Stop receive a caller-owned
	// idempotency key so an uncertain HTTP result can be retried safely.
	Create(context.Context, LeaseRequest) (Lease, error)
	Renew(context.Context, Lease, string) (Lease, error)
	Stop(context.Context, Lease, string) error
}

// Carrier owns the authenticated data-plane attachment. Run must return when
// ctx is canceled. It may keep the same lease and invoke ready again after an
// edge reconnect, but it must never allocate a replacement endpoint.
type Carrier interface {
	Run(context.Context, Lease, func(Lease) error) error
	Close(context.Context) error
}

// LeaseLifecycleOwnership identifies which process is authoritative for
// renewing and stopping a lease. Foreground carriers own the lifecycle by
// default. The production CLI observer delegates it to stable hostd.
type LeaseLifecycleOwnership uint8

const (
	LeaseLifecycleOwned LeaseLifecycleOwnership = iota
	LeaseLifecycleObserved
)

// LeaseLifecycleCarrier lets a carrier explicitly delegate server lease
// mutations to another process while retaining readiness observation.
type LeaseLifecycleCarrier interface {
	LeaseLifecycleOwnership() LeaseLifecycleOwnership
}

// RetryableCarrierError lets a carrier request a bounded reconnect retry while
// preserving the existing lease and URL. Non-retryable setup errors fail fast.
type RetryableCarrierError struct {
	Err error
}

func (e *RetryableCarrierError) Error() string {
	if e == nil || e.Err == nil {
		return ErrCarrierUnavailable.Error()
	}
	return e.Err.Error()
}

func (e *RetryableCarrierError) Unwrap() error {
	if e == nil || e.Err == nil {
		return ErrCarrierUnavailable
	}
	return e.Err
}

// SessionConfig controls one non-persistent foreground preview. Set
// DisableParentWatch only for an embedding process that supplies an equivalent
// owner lifecycle through OwnerDone.
type SessionConfig struct {
	LeaseClient LeaseClient
	Carrier     Carrier

	OwnerMachineID     string
	OwnerSessionID     string
	OwnerSessionKind   string
	Target             LeaseTarget
	AccessMode         string
	UserDeadline       *time.Time
	Duration           time.Duration
	IdempotencyKey     string
	StopIdempotencyKey string
	OwnerDone          <-chan struct{}

	RenewInterval       time.Duration
	ShutdownTimeout     time.Duration
	ReconnectBackoff    time.Duration
	MaxReconnectBackoff time.Duration
	ParentPollInterval  time.Duration
	DisableParentWatch  bool
	LeaseLifecycle      LeaseLifecycleOwnership
	ParentPID           func() int
	Random              io.Reader
	Now                 func() time.Time
	OnRenew             func(Lease)
	// Interrupt, when canceled, also ends the wait between create retries, for a caller
	// whose Start context is detached from user cancellation. It never cancels a create
	// already in flight. Nil means only Start's context.
	Interrupt context.Context
	// Stderr receives one line per create retry; nil means os.Stderr.
	Stderr io.Writer
	// sleep waits between create retries; tests replace it.
	sleep func(context.Context, time.Duration) bool
}

// L41: a create the server answered 409 machine_unreachable reached neither the
// machine nor its edge and is marked failed, so it is retried a bounded number
// of times, each with a new Idempotency-Key. Other codes (machine_route_moving
// included) are returned unchanged, as before.
const (
	unreachableCreateAttempts = 3
	unreachableCreateBudget   = 10 * time.Second
	unreachableDefaultWait    = 2 * time.Second
)

func createLeaseRetryingUnreachable(ctx context.Context, config *SessionConfig, request *LeaseRequest) (Lease, error) {
	stderr := config.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	sleep := config.sleep
	if sleep == nil {
		sleep = sleepWithContext
	}
	waitCtx, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	if config.Interrupt != nil {
		defer context.AfterFunc(config.Interrupt, stopWaiting)()
	}
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		lease, err := config.LeaseClient.Create(ctx, *request)
		var refused *api.APIError
		if err == nil || attempt == unreachableCreateAttempts || !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "machine_unreachable" {
			return lease, err
		}
		wait := refused.RetryAfter
		if wait <= 0 {
			wait = unreachableDefaultWait
		}
		if waited+wait > unreachableCreateBudget {
			return lease, err
		}
		key, keyErr := newSessionIdempotencyKey(config.Random)
		if keyErr != nil {
			return lease, err
		}
		fmt.Fprintf(stderr, "Preview machine or its edge was not reachable; retrying in %s (attempt %d of %d)\n", wait, attempt+1, unreachableCreateAttempts)
		if !sleep(waitCtx, wait) {
			return Lease{}, waitCtx.Err() // canceled by the user, not "machine unreachable"
		}
		waited += wait
		request.IdempotencyKey, config.IdempotencyKey = key, key
	}
}

func sleepWithContext(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Session owns the complete lifetime of one temporary preview lease. It has
// no durable descriptor and therefore has nothing to restore after reboot.
type Session struct {
	config             SessionConfig
	ctx                context.Context
	cancel             context.CancelFunc
	stopIdempotencyKey string
	renewNow           chan struct{} // see renewSoon

	mutationMu sync.Mutex
	mu         sync.RWMutex
	lease      Lease
	ready      Lease
	readySet   bool
	readyErr   error
	result     error

	readyDone chan struct{}
	done      chan struct{}
	readyOnce sync.Once
	closeOnce sync.Once
	closeDone chan struct{}
	closeMu   sync.Mutex
	closeErr  error
	stopOnce  sync.Once
	// detached ends the session without stopping the server lease, so a
	// restarted host runtime can resume the same preview and URL.
	detached atomic.Bool
	// survivesRestart marks a background preview that outlives a host runtime restart:
	// when the host runtime itself shuts down, its lease is left running.
	survivesRestart atomic.Bool
	parent          context.Context
	managerMu       sync.Mutex
	managers        map[*SessionManager]struct{}
}

// Start creates the server-owned lease, starts carrier and renewal loops, and
// returns before readiness. Call WaitReady before publishing the URL.
func Start(ctx context.Context, config SessionConfig) (*Session, error) {
	if ctx == nil {
		return nil, fmt.Errorf("%w: context is required", ErrSessionInvalid)
	}
	config, err := prepareSessionConfig(config)
	if err != nil {
		return nil, err
	}

	request := LeaseRequest{
		OwnerMachineID: config.OwnerMachineID, OwnerSessionID: config.OwnerSessionID, OwnerSessionKind: config.OwnerSessionKind,
		Target: config.Target, AccessMode: config.AccessMode,
		UserDeadline: config.UserDeadline, Duration: config.Duration,
		IdempotencyKey: config.IdempotencyKey,
	}
	if config.Duration > 0 {
		deadline := config.Now().UTC().Add(config.Duration)
		if request.UserDeadline == nil || deadline.Before(request.UserDeadline.UTC()) {
			request.UserDeadline = &deadline
		}
	}
	if request.UserDeadline != nil {
		deadline := request.UserDeadline.UTC()
		request.UserDeadline = &deadline
		config.UserDeadline = &deadline
	}
	lease, err := createLeaseRetryingUnreachable(ctx, &config, &request)
	if err != nil {
		return nil, err
	}
	err = validateSessionLease(lease, config, config.Now())
	if err == nil && config.AccessMode != "" && lease.AccessMode != config.AccessMode { // empty takes the workspace's default
		err = fmt.Errorf("%w: server changed the lease access mode", ErrSessionInvalid)
	}
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), config.ShutdownTimeout)
		cleanupErr := stopLease(cleanupCtx, config.LeaseClient, lease, config.StopIdempotencyKey)
		cancel()
		return nil, errors.Join(err, cleanupErr)
	}
	lease.Generation = leaseGenerationForID(lease.ID, lease.ETag)
	return startSession(ctx, config, lease), nil
}

// StartExisting admits a lease that was already created by the control plane.
// It is the only entry point for dashboard-to-machine dispatch. In particular,
// it never calls LeaseClient.Create, so a rejected or retried dispatch cannot
// mint a second endpoint.
func StartExisting(ctx context.Context, config SessionConfig, lease Lease) (*Session, error) {
	if ctx == nil {
		return nil, fmt.Errorf("%w: context is required", ErrSessionInvalid)
	}
	config, err := prepareSessionConfig(config)
	if err != nil {
		return nil, err
	}
	if err := validateSessionLease(lease, config, config.Now()); err != nil {
		return nil, err
	}
	lease.Generation = leaseGenerationForID(lease.ID, lease.ETag)
	return startSession(ctx, config, lease), nil
}

func prepareSessionConfig(config SessionConfig) (SessionConfig, error) {
	if config.Now == nil {
		config.Now = serverclock.Now
	}
	config.OwnerMachineID = strings.TrimSpace(config.OwnerMachineID)
	config.OwnerSessionID = strings.TrimSpace(config.OwnerSessionID)
	config.Target.Scheme = strings.ToLower(strings.TrimSpace(config.Target.Scheme))
	config.Target.Address = strings.TrimSpace(config.Target.Address)
	config.Target.HostHeader = strings.ToLower(strings.TrimSpace(config.Target.HostHeader))
	config.IdempotencyKey = strings.TrimSpace(config.IdempotencyKey)
	config.StopIdempotencyKey = strings.TrimSpace(config.StopIdempotencyKey)
	config.AccessMode = strings.ToLower(strings.TrimSpace(config.AccessMode))
	if err := validateSessionConfig(config); err != nil {
		return SessionConfig{}, err
	}
	if config.RenewInterval <= 0 {
		config.RenewInterval = PreviewLeaseDefaultRenewInterval
	}
	if config.ShutdownTimeout <= 0 {
		config.ShutdownTimeout = PreviewLeaseDefaultShutdown
	}
	if config.ReconnectBackoff <= 0 {
		config.ReconnectBackoff = PreviewLeaseDefaultReconnect
	}
	if config.MaxReconnectBackoff <= 0 {
		config.MaxReconnectBackoff = PreviewLeaseMaxReconnect
	}
	if config.MaxReconnectBackoff < config.ReconnectBackoff {
		config.MaxReconnectBackoff = config.ReconnectBackoff
	}
	if config.ParentPollInterval <= 0 {
		config.ParentPollInterval = PreviewLeaseParentPoll
	}
	if config.IdempotencyKey == "" {
		key, keyErr := newSessionIdempotencyKey(config.Random)
		if keyErr != nil {
			return SessionConfig{}, fmt.Errorf("%w: generate idempotency key: %w", ErrSessionInvalid, keyErr)
		}
		config.IdempotencyKey = key
	}
	if config.StopIdempotencyKey == "" {
		key, keyErr := newSessionIdempotencyKey(config.Random)
		if keyErr != nil {
			return SessionConfig{}, fmt.Errorf("%w: generate stop idempotency key: %w", ErrSessionInvalid, keyErr)
		}
		config.StopIdempotencyKey = key
	}
	if config.StopIdempotencyKey == config.IdempotencyKey {
		return SessionConfig{}, fmt.Errorf("%w: create and stop idempotency keys must differ", ErrSessionInvalid)
	}
	return config, nil
}

func startSession(ctx context.Context, config SessionConfig, lease Lease) *Session {
	runCtx, cancel := context.WithCancel(ctx)
	session := &Session{
		config: config, ctx: runCtx, cancel: cancel, parent: ctx, stopIdempotencyKey: config.StopIdempotencyKey, lease: lease,
		renewNow: make(chan struct{}, 1), readyDone: make(chan struct{}), done: make(chan struct{}), closeDone: make(chan struct{}), managers: make(map[*SessionManager]struct{}),
	}
	if config.OwnerDone != nil {
		go session.watchOwner(config.OwnerDone)
	}
	if !config.DisableParentWatch {
		parentPID := os.Getppid
		if config.ParentPID != nil {
			parentPID = config.ParentPID
		}
		go session.watchParent(parentPID(), parentPID)
	}
	go session.run()
	return session
}

func validateSessionConfig(config SessionConfig) error {
	if config.LeaseClient == nil || config.Carrier == nil {
		return fmt.Errorf("%w: lease client and carrier are required", ErrSessionInvalid)
	}
	if !validOwnerSessionKind(config.OwnerSessionKind) || strings.TrimSpace(config.OwnerMachineID) == "" || strings.TrimSpace(config.OwnerSessionID) == "" {
		return fmt.Errorf("%w: owner machine and session are required", ErrSessionInvalid)
	}
	if err := validateLeaseTarget(config.Target); err != nil {
		return err
	}
	if config.AccessMode != "" && config.AccessMode != "public" && config.AccessMode != "private" && config.AccessMode != "team" {
		return fmt.Errorf("%w: access mode must be public, private, or team", ErrSessionInvalid)
	}
	if config.LeaseLifecycle != LeaseLifecycleOwned && config.LeaseLifecycle != LeaseLifecycleObserved {
		return fmt.Errorf("%w: lease lifecycle ownership is invalid", ErrSessionInvalid)
	}
	if config.Duration < 0 {
		return fmt.Errorf("%w: duration cannot be negative", ErrSessionInvalid)
	}
	if config.UserDeadline != nil && config.UserDeadline.IsZero() {
		return fmt.Errorf("%w: user deadline is invalid", ErrSessionInvalid)
	}
	return nil
}

func validateLeaseTarget(target LeaseTarget) error {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" && scheme != "file" {
		return fmt.Errorf("%w: target scheme %q is unsupported", ErrSessionInvalid, target.Scheme)
	}
	if strings.TrimSpace(target.Address) == "" || len(target.Address) > 512 || strings.ContainsAny(target.Address, "\r\n") {
		return fmt.Errorf("%w: target address is invalid", ErrSessionInvalid)
	}
	if target.HostHeader != "" && (scheme != "http" && scheme != "https" && scheme != "h2c" || !connectorprotocol.ValidOriginHostName(target.HostHeader)) {
		return fmt.Errorf("%w: target host header is invalid", ErrSessionInvalid)
	}
	return nil
}

func validateSessionLease(lease Lease, config SessionConfig, now time.Time) error {
	if lease.Schema != PreviewTunnelSchemaV1 || lease.Kind != PreviewLeaseKind || !validLeaseID(lease.ID) || !validLeaseID(lease.AccountID) || !validLeaseID(lease.ActorID) {
		return fmt.Errorf("%w: server returned an invalid lease identity", ErrSessionInvalid)
	}
	if !validLeaseID(lease.OwnerMachineID) || !validLeaseID(lease.OwnerSessionID) || lease.OwnerMachineID != config.OwnerMachineID || lease.OwnerSessionID != config.OwnerSessionID || lease.OwnerSessionKind != config.OwnerSessionKind {
		return fmt.Errorf("%w: server returned a lease for a different owner", ErrSessionInvalid)
	}
	if lease.Target != config.Target {
		return fmt.Errorf("%w: server changed the lease target", ErrSessionInvalid)
	}
	if lease.AccessMode != "public" && lease.AccessMode != "private" && lease.AccessMode != "team" || lease.Persistent {
		return fmt.Errorf("%w: lease mode or persistence is invalid", ErrSessionInvalid)
	}
	switch lease.EndpointState {
	case "ready":
		if !validPreviewHTTPSURL(lease.Endpoint) {
			return fmt.Errorf("%w: server returned an invalid HTTPS endpoint", ErrSessionInvalid)
		}
	case "ended":
		if lease.Endpoint != "" || lease.State != "owner_disconnected" && lease.State != "expired" && lease.State != "stopped" {
			return fmt.Errorf("%w: an ended lease must have no endpoint and a terminal state", ErrSessionInvalid)
		}
	case "custom_domain_not_ready":
		if lease.Endpoint != "" || lease.State == "ready" {
			return fmt.Errorf("%w: unavailable custom domain must have no endpoint and cannot be ready", ErrSessionInvalid)
		}
	default:
		return fmt.Errorf("%w: server returned an invalid endpoint state", ErrSessionInvalid)
	}
	if strings.TrimSpace(lease.ETag) == "" {
		return fmt.Errorf("%w: server returned no lease ETag", ErrSessionInvalid)
	}
	if leaseGenerationForID(lease.ID, lease.ETag) < 1 {
		return fmt.Errorf("%w: server returned an invalid lease ETag", ErrSessionInvalid)
	}
	// A foreground lease (no user deadline) outlives a sleep: after a wake the local clock is past its deadline until
	// the first renew reaches the server, and only the server decides when it ended.
	if lease.LeaseDeadline.IsZero() {
		return fmt.Errorf("%w: server returned no lease deadline", ErrSessionInvalid)
	}
	// A passed deadline is an expiry wherever it is noticed: at create, at readiness or in a renewal's answer.
	if lease.UserDeadline != nil && !lease.LeaseDeadline.After(now.UTC()) {
		return fmt.Errorf("%w: %w: lease deadline has already passed", ErrSessionInvalid, ErrLeaseExpired)
	}
	if lease.UserDeadline != nil && !lease.UserDeadline.After(now.UTC()) {
		return fmt.Errorf("%w: %w: user deadline has already passed", ErrSessionInvalid, ErrLeaseExpired)
	}
	if config.UserDeadline != nil && lease.TunnelID == "" {
		if lease.UserDeadline == nil || lease.UserDeadline.After(config.UserDeadline.UTC()) || lease.LeaseDeadline.After(config.UserDeadline.UTC()) {
			return fmt.Errorf("%w: lease exceeds the requested maximum duration", ErrSessionInvalid)
		}
	}
	if !validLeaseState(lease.State) || !validAllocationState(lease.AllocationState) || !validEdgeState(lease.EdgeState) || !validOriginState(lease.OriginState) {
		return fmt.Errorf("%w: server returned an invalid lease state", ErrSessionInvalid)
	}
	return nil
}

func validPreviewHTTPSURL(value string) bool {
	endpoint, err := url.Parse(value)
	return err == nil && endpoint.Scheme == "https" && endpoint.Hostname() != "" && endpoint.User == nil && endpoint.Opaque == "" && endpoint.RawQuery == "" && endpoint.Fragment == "" && (endpoint.Path == "" || endpoint.Path == "/") && (endpoint.RawPath == "" || endpoint.RawPath == "/")
}

func validLeaseState(value string) bool {
	switch value {
	case "allocating", "connecting", "ready", "origin_unavailable", "owner_disconnected", "expired", "stopped":
		return true
	default:
		return false
	}
}

func validLeaseID(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 3 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validActiveLeaseState(value string) bool {
	return value == "allocating" || value == "connecting" || value == "ready" || value == "origin_unavailable"
}

func validAllocationState(value string) bool {
	switch value {
	case "pending", "ready", "failed", "released":
		return true
	default:
		return false
	}
}

func validEdgeState(value string) bool {
	switch value {
	case "pending", "ready", "degraded", "down":
		return true
	default:
		return false
	}
}

func validOriginState(value string) bool {
	switch value {
	case "unknown", "ready", "unavailable":
		return true
	default:
		return false
	}
}

func (s *Session) run() {
	defer safego.Report()
	defer close(s.done)

	renewDone := make(chan error, 1)
	if s.config.LeaseLifecycle == LeaseLifecycleObserved {
		renewDone <- nil
	} else {
		go func() {
			defer safego.Report()
			err := s.renewLoop(s.ctx)
			if err != nil {
				s.cancel()
			}
			renewDone <- err
		}()
	}

	carrierErr := s.runCarrier(s.ctx)
	s.cancel()
	renewErr := <-renewDone

	carrierCloseCtx, cancelCarrierClose := context.WithTimeout(context.Background(), s.config.ShutdownTimeout)
	carrierCloseErr := s.closeCarrier(carrierCloseCtx)
	cancelCarrierClose()
	var leaseStopErr error
	// The server owns expiration. A host clock ahead of the server would turn
	// natural expiry into an explicit stop if we sent one here.
	if s.config.LeaseLifecycle == LeaseLifecycleOwned && !s.leaseOutlivesSession() && !errors.Is(errors.Join(carrierErr, renewErr), ErrLeaseExpired) {
		leaseStopCtx, cancelLeaseStop := context.WithTimeout(context.Background(), s.config.ShutdownTimeout)
		leaseStopErr = stopLease(leaseStopCtx, s.config.LeaseClient, s.currentLease(), s.stopIdempotencyKey)
		cancelLeaseStop()
	}

	primary := carrierErr
	if renewErr != nil {
		primary = errors.Join(primary, renewErr)
	}
	if primary == context.Canceled {
		primary = nil
	}
	result := errors.Join(primary, carrierCloseErr, leaseStopErr)
	s.mu.Lock()
	s.result = result
	if !s.readySet {
		if result == nil {
			s.readyErr = ErrSessionStopped
		} else {
			s.readyErr = result
		}
	}
	s.mu.Unlock()
	s.readyOnce.Do(func() { close(s.readyDone) })
}

func (s *Session) runCarrier(ctx context.Context) error {
	attempt := 0
	for {
		err := s.runCarrierAttempt(ctx)
		if err == nil {
			if ctx.Err() != nil {
				return carrierCancellationResult(ctx, nil)
			}
			return ErrCarrierStopped
		}
		if ctx.Err() != nil {
			return carrierCancellationResult(ctx, err)
		}
		if !retryableCarrier(err) {
			return err
		}
		if err := waitReconnect(ctx, reconnectDelay(s.config.ReconnectBackoff, s.config.MaxReconnectBackoff, attempt)); err != nil {
			return nil
		}
		attempt++
	}
}

func (s *Session) runCarrierAttempt(ctx context.Context) error {
	result := make(chan error, 1)
	lease := s.currentLease()
	go func() {
		defer safego.Report()
		if current, ok := s.config.Carrier.(interface {
			RunWithLease(context.Context, func() Lease, LeaseMutation, func(Lease) error) error
		}); ok {
			result <- current.RunWithLease(ctx, s.currentLease, s.mutateReadiness, s.markReady)
			return
		}
		result <- s.config.Carrier.Run(ctx, lease, s.markReady)
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		select {
		case err := <-result:
			return err
		default:
			return carrierCancellationResult(ctx, nil)
		}
	}
}

func carrierCancellationResult(ctx context.Context, err error) error {
	ctxErr := ctx.Err()
	if ctxErr == nil || err != nil && err != ctxErr {
		return err
	}
	cause := context.Cause(ctx)
	if cause != nil && cause != ctxErr {
		return errors.Join(ctxErr, cause)
	}
	return nil
}

func retryableCarrier(err error) bool {
	var retryable *RetryableCarrierError
	return errors.As(err, &retryable) || errors.Is(err, ErrCarrierUnavailable)
}

func retryableLeaseError(err error) bool {
	var retryable interface{ Retryable() bool }
	if errors.As(err, &retryable) {
		return retryable.Retryable()
	}
	// Any network failure, not only a timeout: a PC just woken from sleep fails its first renewals with "network is
	// unreachable" or a DNS error, and giving up there loses the lease for good (X-26).
	var networkErr net.Error
	return errors.As(err, &networkErr)
}

func reconnectDelay(initial, maximum time.Duration, attempt int) time.Duration {
	return reattach.Backoff(initial, maximum)(attempt + 1)
}

func waitReconnect(ctx context.Context, delay time.Duration) error { return reattach.Wait(ctx, delay) }

func (s *Session) markReady(lease Lease) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	current := s.currentLease()
	if !sameLeaseIdentity(current, lease) {
		return fmt.Errorf("%w: carrier changed the lease identity", ErrSessionInvalid)
	}
	if !isPublishedLease(lease) && (lease.State != "ready" || lease.AllocationState != "ready" || lease.EdgeState != "ready" || lease.OriginState != "ready") {
		return fmt.Errorf("%w: carrier reported readiness before all dimensions were ready", ErrSessionInvalid)
	}
	if lease.ETag == "" {
		lease.ETag = current.ETag
	}
	if lease.CreateOperationID == "" {
		lease.CreateOperationID = current.CreateOperationID
	}
	lease.LazyLifecycle = current.LazyLifecycle
	lease.Generation = leaseGenerationForID(lease.ID, lease.ETag)
	if err := validateSessionLease(lease, s.config, s.config.Now()); err != nil {
		return err
	}
	s.mu.Lock()
	if s.readySet {
		if s.ready.ID != lease.ID {
			s.mu.Unlock()
			return fmt.Errorf("%w: carrier reported a second lease", ErrSessionInvalid)
		}
		if lease.Generation < s.lease.Generation {
			s.mu.Unlock()
			return nil // An already-published readiness completion is stale; retain current authority.
		}
		if lease.Generation == s.lease.Generation {
			s.mu.Unlock()
			return nil
		}
		s.lease = lease
		s.ready = lease
		s.mu.Unlock()
		return s.rekeyManagers(lease)
	}
	s.ready = lease
	// Readiness is a server mutation and therefore advances the strong ETag.
	// Adopt that authoritative lease before the next renewal; otherwise the
	// renewal loop would send the pre-ready generation and falsely lose a live
	// lease.
	s.lease = lease
	s.readySet = true
	s.mu.Unlock()

	if err := s.rekeyManagers(lease); err != nil {
		return err
	}
	s.readyOnce.Do(func() { close(s.readyDone) })
	return nil
}

func (s *Session) rekeyManagers(lease Lease) error {
	s.managerMu.Lock()
	managers := make([]*SessionManager, 0, len(s.managers))
	for manager := range s.managers {
		managers = append(managers, manager)
	}
	s.managerMu.Unlock()
	for _, manager := range managers {
		if err := manager.rekey(s, lease); err != nil {
			s.cancel()
			if errors.Is(err, ErrSessionManagerStopped) {
				return context.Canceled
			}
			return readinessOwnerFailed("owner_ready_rekey", reporting.WithHiddenCause(fmt.Errorf("%w: manager rejected ready lease: %v", ErrLeaseLost, err), err))
		}
	}
	return nil
}

func (s *Session) watchOwner(ownerDone <-chan struct{}) {
	defer safego.Report()
	select {
	case <-ownerDone:
		if s.currentLease().TunnelID == "" { // made permanent, it needs no owner any more: the server ends it
			s.cancel()
		}
	case <-s.ctx.Done():
	}
}

func (s *Session) watchParent(parentPID int, currentParentPID func() int) {
	defer safego.Report()
	if parentPID <= 1 {
		return
	}
	if currentParentPID == nil {
		currentParentPID = os.Getppid
	}
	ticker := time.NewTicker(s.config.ParentPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if currentParentPID() != parentPID {
				s.cancel()
				return
			}
		}
	}
}

func (s *Session) closeCarrier(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.closeOnce.Do(func() {
		go func() {
			err := s.config.Carrier.Close(ctx)
			s.closeMu.Lock()
			s.closeErr = err
			s.closeMu.Unlock()
			close(s.closeDone)
		}()
	})
	select {
	case <-s.closeDone:
		s.closeMu.Lock()
		err := s.closeErr
		s.closeMu.Unlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func stopLease(ctx context.Context, client LeaseClient, lease Lease, idempotencyKey string) error {
	completed := make(chan error, 1)
	go func() {
		completed <- client.Stop(ctx, lease, idempotencyKey)
	}()
	return awaitStop(ctx, completed)
}

// awaitStop is the Stop's outcome. A Stop that completed as the context ended is a completed Stop, not a failed one
// (as Session.Close does): the result that is there wins over a context that is done.
func awaitStop(ctx context.Context, completed <-chan error) error {
	select {
	case err := <-completed:
		return err
	case <-ctx.Done():
		select {
		case err := <-completed:
			return err
		default:
			return ctx.Err()
		}
	}
}

func (s *Session) currentLease() Lease {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lease
}

// Key returns the current manager identity. The generation is derived from
// the strong canonical ETag and changes on every successful renewal.
func (s *Session) Key() SessionKey {
	lease := s.currentLease()
	return SessionKey{LeaseID: lease.ID, OwnerSessionID: lease.OwnerSessionID, Generation: lease.Generation}
}

func (s *Session) attachManager(manager *SessionManager) {
	s.managerMu.Lock()
	s.managers[manager] = struct{}{}
	s.managerMu.Unlock()
}

func (s *Session) detachManager(manager *SessionManager) {
	s.managerMu.Lock()
	delete(s.managers, manager)
	s.managerMu.Unlock()
}

// WaitReady returns the lease only after all readiness dimensions have been
// confirmed by the carrier. This is the only URL publication boundary.
func (s *Session) WaitReady(ctx context.Context) (Lease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-s.readyDone:
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.readySet {
			return s.ready, nil
		}
		if s.readyErr != nil {
			return Lease{}, s.readyErr
		}
		return Lease{}, ErrSessionStopped
	case <-ctx.Done():
		return Lease{}, ctx.Err()
	}
}

// URL exposes no endpoint before readiness. A reconnect never changes the
// returned value while the owner lease remains valid.
func (s *Session) URL() (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.readySet || !isPublishedLease(s.lease) {
		return "", false
	}
	return s.lease.Endpoint, true
}

// Wait blocks until carrier and lease cleanup complete.
func (s *Session) Wait() error {
	<-s.done
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.result
}

// Stop cancels owner work and waits for bounded carrier and lease cleanup.
func (s *Session) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.stopOnce.Do(func() {
		s.cancel()
	})
	select {
	case <-s.done:
		return s.Wait()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) leaseOutlivesSession() bool {
	return s.detached.Load() || s.survivesRestart.Load() && s.parent.Err() != nil
}

// Detach ends the local session and leaves the server lease running. The caller
// owns resuming it (or letting the server release it after the owner grace).
func (s *Session) Detach(ctx context.Context) error {
	s.detached.Store(true)
	return s.Stop(ctx)
}

func newSessionIdempotencyKey(source io.Reader) (string, error) {
	if source == nil {
		source = cryptorand.Reader
	}
	id, err := uuid.NewRandomFromReader(source)
	if err != nil {
		return "", err
	}
	return "operation_" + id.String(), nil
}

func leaseGenerationForID(id, etag string) int64 {
	value := strings.TrimSpace(etag)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return 0
	}
	parts := strings.Split(strings.Trim(value, `"`), ":")
	if len(parts) != 4 || parts[0] != "ptv1" || parts[1] != PreviewLeaseKind {
		return 0
	}
	decoded, err := base64url.Decode(parts[2])
	if err != nil || string(decoded) != id || base64.RawURLEncoding.EncodeToString(decoded) != parts[2] {
		return 0
	}
	generation, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || generation < 1 {
		return 0
	}
	return generation
}

const (
	OwnerSessionLocalLease  = "local_lease"
	OwnerSessionForeground  = "foreground"
	OwnerSessionLazyRuntime = "lazy_runtime"
)

func validOwnerSessionKind(kind string) bool {
	return kind == OwnerSessionLocalLease || kind == OwnerSessionForeground || kind == OwnerSessionLazyRuntime
}

// renewIntervalFor is how often a daemon-owned preview renews its lease.
func renewIntervalFor(ownerSessionKind string, userDeadline *time.Time) time.Duration {
	if ownerSessionKind == OwnerSessionLocalLease && userDeadline != nil {
		return PreviewLeaseBackgroundRenewInterval
	}
	return PreviewLeaseDefaultRenewInterval
}
