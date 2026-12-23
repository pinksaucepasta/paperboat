// Package leasedispatch delivers one canonical tunnel lease projection to
// the selected online machine. It owns transport and credential minting, but
// never owns lease persistence or readiness state.
package leasedispatch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/canonicaljson"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	DefaultTimeout = 25 * time.Second
	maximumTimeout = 30 * time.Second
	maxResponse    = 32 << 10
	maxRequest     = 32 << 10
	// DefaultAttemptTimeout bounds one delivery attempt, so a frozen edge costs one attempt and the
	// next attempt goes to another edge of the route within the dispatch timeout.
	DefaultAttemptTimeout = 5 * time.Second
	maxAttempts           = 3
	// answerReserve ends a dispatch before its caller's own deadline, so there is time left to record the
	// outcome and answer with the dispatch's own timeout code. The API request deadline equals the dispatch
	// timeout and starts first; without this the request timeout answers instead.
	answerReserve = time.Second
	// slowDispatch is the duration from which a successful dispatch is logged.
	slowDispatch = 2 * time.Second
)

var (
	ErrInvalidConfiguration = errors.New("temporary tunnel dispatcher configuration is invalid")
	ErrMachineOffline       = errors.New("tunnel dispatch machine is offline")
	ErrRouteUnavailable     = errors.New("tunnel dispatch route is unavailable")
)

// DispatchError is safe for callers and logs. It deliberately does not carry
// response bodies, URLs containing credentials, or bearer tokens.
type DispatchError struct {
	Code      string
	Uncertain bool
	Retryable bool
	Cause     error
	// TargetHost is the runtime host dialled (no path, query or credential),
	// set only when the dial or TLS handshake failed.
	TargetHost string
	// tags is where the dispatch spent its time, for the failure report.
	tags map[string]string
}

// DispatchTags returns bounded, content-free report tags: identifiers, an edge address and durations.
func (e *DispatchError) DispatchTags() map[string]string {
	if e == nil {
		return nil
	}
	return e.tags
}

func (e *DispatchError) Error() string {
	if e == nil || e.Code == "" {
		return "tunnel dispatch failed"
	}
	return "tunnel dispatch " + e.Code
}

func (e *DispatchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *DispatchError) Is(target error) bool {
	other, ok := target.(*DispatchError)
	return ok && other != nil && e != nil && other.Code == e.Code && other.Uncertain == e.Uncertain
}

// UncertainOutcome lets the policy service classify transport failures without
// importing this transport package (which would create a package cycle).
func (e *DispatchError) UncertainOutcome() bool { return e != nil && e.Uncertain }

// MachineRoute is returned only for a currently eligible helper route. The
// database resolver always returns an HTTPS base URL. Tests and controlled
// local adapters may use an HTTP base URL, but never a URL with userinfo,
// query, fragment, or a non-root path.
type MachineRoute struct {
	Shared        bool
	EnvironmentID string
	BaseURL       string
}

type MachineRouteResolver interface {
	ResolveLeaseDispatchRoute(context.Context, string, string) (MachineRoute, error)
}

type Config struct {
	Resolver MachineRouteResolver
	Signer   *mint.Provider
	Issuer   string
	Client   *http.Client
	Timeout  time.Duration
	Now      func() time.Time
	NewJTI   func() (string, error)
	// AttemptTimeout bounds one attempt; zero uses DefaultAttemptTimeout. Attempts stop at Timeout.
	AttemptTimeout time.Duration
	// Prune, when set, closes pooled connections to edges that no longer serve the runtime host
	// before each attempt (runtimeattachment.EdgeDialer.Prune).
	Prune func(context.Context, string) (int, error)
	// Logger receives one line per failed or slow dispatch; nil uses slog.Default.
	Logger *slog.Logger
}

type Dispatcher struct {
	resolver       MachineRouteResolver
	signer         *mint.Provider
	issuer         string
	client         *http.Client
	timeout        time.Duration
	now            func() time.Time
	newJTI         func() (string, error)
	logger         *slog.Logger
	slow           time.Duration
	prune          func(context.Context, string) (int, error)
	attemptTimeout time.Duration
	maxAttempts    int
	edgesMu        sync.Mutex
	edges          map[string]string // edge address to node ID, as last looked up
}

func New(config Config) (*Dispatcher, error) {
	if config.Resolver == nil || config.Signer == nil || strings.TrimSpace(config.Issuer) == "" {
		return nil, ErrInvalidConfiguration
	}
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > maximumTimeout {
		return nil, ErrInvalidConfiguration
	}
	attemptTimeout := config.AttemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = DefaultAttemptTimeout
	}
	if attemptTimeout > timeout {
		attemptTimeout = timeout
	}
	now := config.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	newJTI := config.NewJTI
	if newJTI == nil {
		newJTI = randomJTI
	}
	client := config.Client
	if client == nil {
		client = &http.Client{}
	}
	// A redirect would forward a one-shot credential to an untrusted host.
	// Clone the client so a caller's reusable client is not mutated.
	transportClient := *client
	// No client Timeout: requestCtx carries the dispatch deadline, so an
	// overall timeout is always seen as the request context ending (uncertain
	// "timeout"), never as a dial-phase machine_unreachable.
	transportClient.Timeout = 0
	transportClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("tunnel dispatch redirect rejected")
	}
	return &Dispatcher{resolver: config.Resolver, signer: config.Signer, issuer: strings.TrimSpace(config.Issuer), client: &transportClient, timeout: timeout, now: now, newJTI: newJTI, logger: config.Logger, slow: slowDispatch, prune: config.Prune, attemptTimeout: attemptTimeout, maxAttempts: maxAttempts}, nil
}

// Dispatch validates the canonical projection, resolves the selected
// machine's active helper route, mints a short-lived operation-bound token,
// and makes one bounded HTTP request. It never changes lease state itself.
func (d *Dispatcher) Dispatch(ctx context.Context, request tunnellease.DispatchRequest) (result tunnellease.DispatchOutcome, failure error) {
	if d == nil || ctx == nil {
		return tunnellease.DispatchOutcome{}, ErrInvalidConfiguration
	}
	timing := newDispatchTiming(ctx)
	timing.remember = d.rememberEdge
	defer func() { d.report(ctx, request, timing, result, failure) }()
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) > 2*answerReserve {
		var cancelEarly context.CancelFunc
		ctx, cancelEarly = context.WithDeadline(ctx, deadline.Add(-answerReserve))
		defer cancelEarly()
	}
	now := d.now().UTC()
	if err := request.Validate(now); err != nil {
		return tunnellease.DispatchOutcome{}, err
	}
	if now.After(request.LeaseDeadline.UTC()) {
		return tunnellease.DispatchOutcome{}, &DispatchError{Code: "lease_expired", Retryable: false, Cause: errLeaseExpired}
	}
	var route MachineRoute
	var err error
	timing.resolveStarted()
	if request.Lazy != nil {
		resolver, ok := d.resolver.(interface {
			ResolveLazyLeaseDispatchRoute(context.Context, tunnellease.DispatchRequest) (MachineRoute, error)
		})
		if !ok {
			return tunnellease.DispatchOutcome{}, ErrRouteUnavailable
		}
		route, err = resolver.ResolveLazyLeaseDispatchRoute(ctx, request)
	} else {
		route, err = d.resolver.ResolveLeaseDispatchRoute(ctx, request.AccountID, request.OwnerMachineID)
	}
	timing.resolveDone(err)
	if err != nil {
		if pureRouteUnavailable(err) {
			return tunnellease.DispatchOutcome{}, &DispatchError{Code: "machine_unavailable", Retryable: true, Cause: err}
		}
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("route_resolution_failed", err)
	}
	if route.Shared && request.AccessMode == "public" {
		return tunnellease.DispatchOutcome{}, tunnelstore.ErrLeasePublicationDenied
	}
	endpoint, err := dispatchEndpoint(route.BaseURL)
	if err != nil {
		return tunnellease.DispatchOutcome{}, &DispatchError{Code: "route_unavailable", Retryable: true, Cause: err}
	}
	expiresAt := admission.Expiry(d.signer, now)
	if request.LeaseDeadline.Before(expiresAt) {
		expiresAt = request.LeaseDeadline.UTC()
	}
	if !expiresAt.After(now) {
		return tunnellease.DispatchOutcome{}, &DispatchError{Code: "lease_expired", Retryable: false, Cause: errLeaseExpired}
	}
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > maxRequest {
		return tunnellease.DispatchOutcome{}, &DispatchError{Code: "request_encoding_failed", Retryable: false, Cause: err}
	}
	requestCtx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	// Each attempt has its own bound and its own connection outcome. An attempt that timed out or
	// failed before any answer closes its connection (a frozen edge must never be reused) and the next
	// attempt prefers another edge of the route, within the dispatch's overall budget. Redelivery is
	// safe: the machine binds a launch to its operation and idempotency key, and each attempt carries
	// a fresh one-shot credential.
	var avoid []string
	var uncertain error
	for attempt := 1; ; attempt++ {
		if d.prune != nil {
			if host, hostErr := dispatchHost(endpoint); hostErr == nil {
				_, _ = d.prune(requestCtx, host)
			}
		}
		result := d.attempt(requestCtx, timing, request, route, endpoint, now, expiresAt, payload, avoid)
		timing.tryDone(result.edgeIP, result.reused, dispatchErrorClass(result.err, result.outcome), result.spent)
		if result.err == nil {
			return result.outcome, nil
		}
		var dispatchErr *DispatchError
		if uncertain == nil && errors.As(result.err, &dispatchErr) && dispatchErr.Uncertain {
			uncertain = result.err
		}
		if !result.retry || attempt >= d.maxAttempts || requestCtx.Err() != nil {
			if uncertain != nil && errors.As(result.err, &dispatchErr) && !dispatchErr.Uncertain {
				// An earlier attempt may have reached the machine: the outcome is not certain.
				return tunnellease.DispatchOutcome{}, uncertain
			}
			return tunnellease.DispatchOutcome{}, result.err
		}
		if result.edgeIP != "" {
			avoid = append(avoid, result.edgeIP)
		}
	}
}

type attemptResult struct {
	outcome tunnellease.DispatchOutcome
	err     error
	retry   bool // no answer came back and another edge may take the request
	edgeIP  string
	reused  bool
	spent   time.Duration
}

// attempt makes one bounded request with a fresh credential. Its connection is closed when the
// attempt ends without a complete answer.
func (d *Dispatcher) attempt(requestCtx context.Context, timing *dispatchTiming, request tunnellease.DispatchRequest, route MachineRoute, endpoint string, now, expiresAt time.Time, payload []byte, avoid []string) (result attemptResult) {
	started := time.Now()
	var connMu sync.Mutex
	var conn net.Conn
	defer func() {
		result.spent = time.Since(started)
		connMu.Lock()
		if conn != nil && conn.RemoteAddr() != nil {
			result.edgeIP = hostOnly(conn.RemoteAddr().String())
		}
		if result.err != nil && conn != nil {
			_ = conn.Close()
		}
		connMu.Unlock()
	}()
	jti, err := d.newJTI()
	if err != nil || strings.TrimSpace(jti) == "" {
		return attemptResult{err: &DispatchError{Code: "credential_mint_failed", Uncertain: false, Retryable: true, Cause: err}}
	}
	userDeadline := utcTime(request.UserDeadline)
	token, err := admission.Sign(d.signer, mint.CredentialInput{
		Issuer: d.issuer, Audience: "paperboat-machine", Subject: request.ActorID, JTI: jti,
		IssuedAt: now, ExpiresAt: expiresAt, CredentialClass: "tunnel_launch", Scopes: []string{"tunnel:launch"},
		EnvironmentID: route.EnvironmentID, AccountID: request.AccountID, MachineID: request.OwnerMachineID,
		UserID: request.ActorID, ActorID: request.ActorID, OperationID: request.OperationID,
		TunnelID: request.TunnelID, OwnerSessionID: request.OwnerSessionID, OwnerSessionKind: request.OwnerSessionKind,
		IdempotencyKey: request.IdempotencyKey, RequestID: request.RequestID, CorrelationID: request.CorrelationID,
		TargetScheme: request.Target.Scheme, TargetAddress: request.Target.Address, AccessMode: request.AccessMode,
		Endpoint: request.Endpoint, LeaseDeadline: request.LeaseDeadline, UserDeadline: userDeadline,
		LeaseETag: request.LeaseETag, State: request.State, AllocationState: request.AllocationState,
		EdgeState: request.EdgeState, OriginState: request.OriginState, CreatedAt: request.CreatedAt,
		LastRenewedAt: request.LastRenewedAt, ExpectedGeneration: request.ExpectedGeneration, RequestHash: request.RequestHash,
	})
	if err != nil {
		return attemptResult{err: &DispatchError{Code: "credential_mint_failed", Retryable: false, Cause: err}}
	}
	attemptCtx, cancelAttempt := context.WithTimeout(requestCtx, d.attemptTimeout)
	defer cancelAttempt()
	attemptCtx = runtimeattachment.WithAvoidEdges(attemptCtx, avoid)
	httpRequest, err := http.NewRequestWithContext(timing.trace(attemptCtx), http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return attemptResult{err: &DispatchError{Code: "request_encoding_failed", Retryable: false, Cause: err}}
	}
	httpRequest.Header.Set("Authorization", "Bearer "+token)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	httpRequest.Header.Set("Cache-Control", "no-store")
	if reference := supportref.FromContext(requestCtx); reference != "" {
		// The API request's reference, so the edge's and the device's lines about this launch carry it.
		httpRequest.Header.Set(supportref.Header, reference)
	}
	// Track whether any request byte left this process. A failure before that
	// (dial, TLS handshake: e.g. the edge has no certificate for the runtime
	// name) cannot have reached the machine, so the outcome is certain and the
	// temporary tunnel fails cleanly instead of staying allocating.
	var wroteRequest, tlsStarted atomic.Bool
	// Derived from the request's context, which already carries the timing hooks.
	httpRequest = httpRequest.WithContext(httptrace.WithClientTrace(httpRequest.Context(), &httptrace.ClientTrace{
		TLSHandshakeStart: func() { tlsStarted.Store(true) },
		WroteHeaderField:  func(string, []string) { wroteRequest.Store(true) },
		WroteHeaders:      func() { wroteRequest.Store(true) },
		GotConn: func(info httptrace.GotConnInfo) {
			connMu.Lock()
			conn, result.reused = info.Conn, info.Reused
			connMu.Unlock()
		},
	}))
	timing.sending()
	response, err := d.client.Do(httpRequest)
	if err != nil {
		// The request context ending is the caller's (or the whole budget's) end: no retry then.
		retry := requestCtx.Err() == nil
		if !wroteRequest.Load() && requestCtx.Err() == nil && networkUnreached(err, tlsStarted.Load()) {
			return attemptResult{err: &DispatchError{Code: "machine_unreachable", Retryable: true, Cause: err, TargetHost: httpRequest.URL.Hostname()}, retry: retry}
		}
		return attemptResult{err: classifyTransportError(attemptCtx, err), retry: retry}
	}
	outcome, decodeErr := decodeOutcome(response.Body, request, response.StatusCode)
	closeErr := response.Body.Close()
	if closeErr != nil {
		return attemptResult{err: uncertainDispatchError("remote_response_close_failed", errors.Join(decodeErr, closeErr))}
	}
	if decodeErr != nil {
		return attemptResult{err: decodeErr}
	}
	return attemptResult{outcome: outcome}
}

func dispatchHost(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	return parsed.Hostname(), nil
}

func pureRouteUnavailable(err error) (unavailable bool) {
	return allErrorLeavesMatch(err, ErrMachineOffline, ErrRouteUnavailable, sql.ErrNoRows)
}

func allErrorLeavesMatch(err error, allowed ...error) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	if err == nil || len(allowed) == 0 {
		return false
	}
	nodes, found := 0, false
	var visit func(error, int) bool
	visit = func(current error, depth int) bool {
		if current == nil || depth >= 8 || nodes >= 32 {
			return false
		}
		typ := reflect.TypeOf(current)
		value := reflect.ValueOf(current)
		if typ == nil || (value.Kind() == reflect.Ptr || value.Kind() == reflect.Interface || value.Kind() == reflect.Map || value.Kind() == reflect.Slice || value.Kind() == reflect.Func) && value.IsNil() {
			return false
		}
		nodes++
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !visit(child, depth+1) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return visit(wrapped.Unwrap(), depth+1)
		}
		if !typ.Comparable() {
			return false
		}
		for _, candidate := range allowed {
			if typ == reflect.TypeOf(candidate) && current == candidate {
				found = true
				return true
			}
		}
		return false
	}
	return visit(err, 0) && found
}

var errLeaseExpired = errors.New("tunnel lease deadline has passed")
var errRemoteResponseInvalid = errors.New("tunnel dispatch response is invalid")

// networkUnreached reports a network dial or TLS handshake failure. Caller
// cancels, route moves and local failures (the PostgreSQL route lookup in the
// edge dialer) are not, and keep their usual classification.
func networkUnreached(err error, tlsStarted bool) bool {
	// A dial's own timeout (net.Dialer.Timeout) wraps context.DeadlineExceeded
	// but wrote nothing; the caller checks that the request context is alive.
	if errors.Is(err, runtimeattachment.ErrRouteMoving) || errors.Is(err, context.Canceled) {
		return false
	}
	var connectErr *pgconn.ConnectError
	var pgErr *pgconn.PgError
	if errors.As(err, &connectErr) || errors.As(err, &pgErr) {
		return false
	}
	if tlsStarted {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func classifyTransportError(ctx context.Context, err error) error {
	if errors.Is(err, runtimeattachment.ErrRouteMoving) {
		// No edge could take the request, so nothing reached the machine.
		return &DispatchError{Code: "machine_route_moving", Retryable: true, Cause: err}
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return uncertainDispatchError("timeout", err)
	}
	if allErrorLeavesMatch(err, context.Canceled) || err == nil && ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return uncertainDispatchError("canceled", err)
	}
	return uncertainDispatchError("transport_failed", err)
}

func decodeOutcome(reader io.Reader, request tunnellease.DispatchRequest, status int) (tunnellease.DispatchOutcome, error) {
	raw, err := io.ReadAll(io.LimitReader(reader, maxResponse+1))
	if err != nil {
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_response_read_failed", err)
	}
	if len(raw) > maxResponse {
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_invalid_response", errRemoteResponseInvalid)
	}
	if err := canonicaljson.RejectDuplicateFields(raw); err != nil {
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_invalid_response", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var outcome tunnellease.DispatchOutcome
	if err := decoder.Decode(&outcome); err != nil {
		if status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
			return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_uncertain", err)
		}
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_invalid_response", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = errRemoteResponseInvalid
		}
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_invalid_response", err)
	}
	if outcome.Schema != tunnellease.Schema || outcome.Kind != tunnellease.LeaseDispatchKind || outcome.TunnelID != request.TunnelID || outcome.OperationID != request.OperationID || outcome.Generation < request.ExpectedGeneration {
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_binding_mismatch", errRemoteResponseInvalid)
	}
	if outcome.State != "accepted" && outcome.State != "ready" && outcome.State != "failed" {
		return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_invalid_response", errRemoteResponseInvalid)
	}
	if status < 200 || status >= 300 {
		if outcome.State == "failed" {
			return outcome, nil
		}
		if status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
			return tunnellease.DispatchOutcome{}, uncertainDispatchError("remote_uncertain", nil)
		}
		return tunnellease.DispatchOutcome{}, &DispatchError{Code: "remote_rejected", Retryable: false}
	}
	return outcome, nil
}

func uncertainDispatchError(code string, cause error) *DispatchError {
	return &DispatchError{Code: code, Uncertain: true, Retryable: true, Cause: errors.Join(tunnellease.ErrDispatchUncertain, cause)}
}

func dispatchEndpoint(base string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	parsed, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrRouteUnavailable, err)
	}
	if (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawPath != "" {
		return "", ErrRouteUnavailable
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", ErrRouteUnavailable
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/v1/tunnel-launches"
	parsed.RawPath = ""
	return parsed.String(), nil
}

func utcTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	result := value.UTC()
	return &result
}

func randomJTI() (string, error) {
	value, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "token_" + value.String(), nil
}

// DBMachineRouteResolver binds route eligibility to the selected user machine
// rather than merely looking up an environment route. This prevents a route
// for another online machine in the same environment from receiving a lease.
type DBMachineRouteResolver struct {
	DB *db.DB
}

func (r DBMachineRouteResolver) ResolveLeaseDispatchRoute(ctx context.Context, accountID, machineID string) (MachineRoute, error) {
	if r.DB == nil || strings.TrimSpace(accountID) == "" || strings.TrimSpace(machineID) == "" {
		return MachineRoute{}, ErrRouteUnavailable
	}
	var issuer, environment string
	var shared bool
	err := r.DB.SQL().QueryRowContext(ctx, `SELECT user_id,environment_id,m.user_id<>$2 OR m.owner_team_id IS NOT NULL FROM paperboat.user_machines m WHERE m.id=$1 AND paperboat.machine_capability_allowed($2,m.id,'tunnel_manage') AND m.state='online' AND m.seat_state='occupied' AND m.online AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.disconnected_at IS NULL AND m.configured_capabilities @> ARRAY['tunnel_host']::text[] AND m.observed_capabilities @> ARRAY['tunnel_host']::text[]`, machineID, accountID).Scan(&issuer, &environment, &shared)
	if errors.Is(err, sql.ErrNoRows) {
		return MachineRoute{}, ErrMachineOffline
	}
	if err != nil {
		return MachineRoute{}, err
	}

	route, err := r.DB.Queries().GetActiveHelperRouteForMachine(ctx, dbsqlc.GetActiveHelperRouteForMachineParams{MachineID: machineID, AccountID: issuer})
	if errors.Is(err, sql.ErrNoRows) {
		return MachineRoute{}, ErrRouteUnavailable
	}
	if err != nil {
		return MachineRoute{}, err
	}
	ingressURL, err := runtimeattachment.IngressURL(ctx, r.DB, environment, route.PublicHost)
	if err != nil {
		return MachineRoute{}, errors.Join(ErrRouteUnavailable, err)
	}
	return MachineRoute{Shared: shared, EnvironmentID: environment, BaseURL: ingressURL}, nil
}

// ResolveLazyLeaseDispatchRoute accepts only a live activation binding. It
// cannot grant ordinary tunnel management to a private-access-only machine.
func (r DBMachineRouteResolver) ResolveLazyLeaseDispatchRoute(ctx context.Context, request tunnellease.DispatchRequest) (MachineRoute, error) {
	if r.DB == nil || request.Lazy == nil || request.AccessMode == "public" {
		return MachineRoute{}, ErrRouteUnavailable
	}
	store, err := tunnelstore.New(r.DB)
	if err != nil {
		return MachineRoute{}, err
	}
	shared, err := store.VerifyLazyTunnelLeaseV1(ctx, tunnelstore.LazyLeaseAuthority{AccountID: request.AccountID, MachineID: request.OwnerMachineID, OwnerSessionID: request.OwnerSessionID, OwnerSessionKind: request.OwnerSessionKind, TargetScheme: request.Target.Scheme, TargetAddress: request.Target.Address, Endpoint: request.Endpoint, ActivationID: request.IdempotencyKey, TunnelID: request.TunnelID, PolicyID: request.Lazy.PolicyID, PolicyGeneration: request.Lazy.PolicyGeneration, InstallationGeneration: request.Lazy.InstallationGeneration})
	if err != nil {
		if err == tunnelstore.ErrOwnerNotFound {
			return MachineRoute{}, ErrMachineOffline
		}
		return MachineRoute{}, err
	}
	route, err := r.DB.Queries().GetActiveHelperRouteForMachine(ctx, dbsqlc.GetActiveHelperRouteForMachineParams{MachineID: request.OwnerMachineID, AccountID: request.AccountID})
	if err != nil {
		if err == pgx.ErrNoRows {
			return MachineRoute{}, ErrRouteUnavailable
		}
		return MachineRoute{}, err
	}
	ingressURL, err := runtimeattachment.IngressURL(ctx, r.DB, route.EnvironmentID, route.PublicHost)
	if err != nil {
		return MachineRoute{}, errors.Join(ErrRouteUnavailable, err)
	}
	return MachineRoute{Shared: shared, EnvironmentID: route.EnvironmentID, BaseURL: ingressURL}, nil
}
