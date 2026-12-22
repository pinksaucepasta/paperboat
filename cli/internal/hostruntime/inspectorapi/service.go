// Package inspectorapi owns the daemon-local inspector HTTP surface: bounded
// sanitized retrieval and deliberate audited replay for HTTP(S) tunnel
// captures. It serves literal loopback only; every call carries a
// server-minted inspector grant token identifying its principal, and every
// operation re-verifies that grant against live server authority before
// touching the store. Nothing is archived at the control plane or edge;
// every response is no-store. The daemon owner token is never accepted here
// and teammates never receive it.
package inspectorapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/shared/boundedread"
)

const (
	SchemaV1        = "paperboat.inspector/v1"
	maxRequestBytes = 64 << 10
	// grantHeader carries the server-minted inspector grant token. It is
	// write-only: accepted on input, never logged, never returned.
	grantHeader = "X-Paperboat-Inspector-Grant"
)

var (
	ErrInvalid = errors.New("invalid inspector request")
	// ErrDenied reports a grant failure (unknown, revoked, expired, stale or
	// unauthorized). Callers may retry once with a freshly issued credential;
	// repeated denial must surface, never loop.
	ErrDenied = errors.New("inspector grant denied")
	// ErrUpstream reports an unreachable authority backend. Callers must not
	// treat it as a denial and must not retry issuance for it.
	ErrUpstream = errors.New("inspector authority unavailable")
)

// Decision is one live server authorization for a presented grant token.
// Freshness comes from the server (IssuedAt/ExpiresAt, 10-second decisions),
// never from daemon-local clocks.
type Decision struct {
	Principal          string
	Owner              string
	ResourceKind       string
	ResourceID         string
	RouteID            string
	ResourceGeneration uint64
	RouteGeneration    uint64
	TargetGeneration   uint64
	CredentialID       string
	IssuedAt           time.Time
	ExpiresAt          time.Time
}

// AuthorizeFunc re-verifies one grant token against live server authority for
// an exact resource/route/action. Implementations must fail closed on every
// drift and must never mint authority locally.
type AuthorizeFunc func(ctx context.Context, grantToken, kind, resource, route, action string) (Decision, error)

// Service composes one shared Store, its replay Manager and the current
// target-bound forwarder Registry behind per-principal server decisions.
type Service struct {
	store       *inspector.Store
	manager     *inspector.Manager
	registry    *inspector.Registry
	authorize   AuthorizeFunc
	now         func() time.Time
	reads       chan struct{}
	lifecycleMu sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
}

type Config struct {
	Store     *inspector.Store
	Manager   *inspector.Manager
	Registry  *inspector.Registry
	Authorize AuthorizeFunc
	Now       func() time.Time
}

func New(config Config) (*Service, error) {
	if config.Store == nil || config.Registry == nil || config.Authorize == nil {
		return nil, ErrInvalid
	}
	manager := config.Manager
	if manager == nil {
		manager = inspector.NewManager(config.Store)
	}
	if manager == nil {
		return nil, ErrInvalid
	}
	now := config.Now
	if now == nil {
		now = serverclock.Now
	}
	return &Service{store: config.Store, manager: manager, registry: config.Registry, authorize: config.Authorize, now: now, reads: make(chan struct{}, inspector.MaxConcurrentReads)}, nil
}

// Start and Shutdown tie all retention work to the stable daemon, including
// idle periods with no traffic or inspector clients.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil || ctx.Err() != nil {
		return ErrInvalid
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.cancel != nil {
		return ErrInvalid
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel, s.done = cancel, make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(s.done)
		managerDone := make(chan struct{})
		go func() { defer safego.Report(); defer close(managerDone); s.manager.Run(runCtx) }()
		s.store.Run(runCtx)
		<-managerDone
	}()
	return nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.lifecycleMu.Lock()
	cancel, done := s.cancel, s.done
	s.lifecycleMu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Store exposes the shared capture store for forwarding owners. It never
// leaves the daemon process.
func (s *Service) Store() *inspector.Store { return s.store }

// Registry exposes the current replay bindings for forwarding owners.
func (s *Service) Registry() *inspector.Registry { return s.registry }

// Manager exposes deliberate replay for tests.
func (s *Service) Manager() *inspector.Manager { return s.manager }

func (s *Service) currentTime() time.Time {
	if s == nil || s.now == nil {
		return serverclock.Now().UTC()
	}
	return s.now().UTC()
}

func loopbackOnly(request *http.Request) bool {
	if request == nil {
		return false
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(request.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(request.RemoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (s *Service) authorized(request *http.Request) (string, bool) {
	if request == nil {
		return "", false
	}
	token := strings.TrimSpace(request.Header.Get(grantHeader))
	if token == "" || len(token) > 512 || strings.ContainsAny(token, "\x00\r\n\t ") {
		return "", false
	}
	return token, true
}

var errInspectorResponseTooLarge = errors.New("inspector response exceeds its encoded size limit")

func requestContext(request *http.Request) context.Context {
	if request == nil {
		return context.Background()
	}
	return request.Context()
}

func observeInspectorFailure(ctx context.Context, operation, stage, code string, err error) {
	if err == nil || allErrorLeavesMatch(err, func(leaf error) bool {
		return leaf == context.Canceled || leaf == context.DeadlineExceeded
	}) {
		return
	}
	errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", operation, stage, code, err)
}

func observeInspectorOperationFailure(ctx context.Context, operation string, err error) {
	if err == nil || expectedInspectorOutcome(err) || httpAttemptWasObserved(err) {
		return
	}
	stage, code := "diagnostic_storage", "diagnostic_storage_unavailable"
	if operation == "inspector_authorization" {
		stage, code = peerAuthorityStage, peerAuthorityCode
	} else if allErrorLeavesMatch(err, func(leaf error) bool { return leaf == inspector.ErrAmbiguousReplay }) {
		stage, code = "delivery", "transport_failed"
	}
	errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", operation, stage, code, err)
}

func expectedInspectorOutcome(err error) bool {
	if err == nil {
		return false
	}
	if allErrorLeavesMatch(err, func(leaf error) bool {
		return leaf == context.Canceled || leaf == context.DeadlineExceeded
	}) {
		return true
	}
	if isUpstreamAuthorityError(err) {
		return false
	}
	return allErrorLeavesMatch(err, func(leaf error) bool {
		if leaf == context.Canceled || leaf == context.DeadlineExceeded {
			return true
		}
		switch leaf {
		case ErrInvalid, ErrDenied,
			inspector.ErrInvalid, inspector.ErrDisabled, inspector.ErrForbidden,
			inspector.ErrStaleAuthority, inspector.ErrStaleGeneration, inspector.ErrNotFound,
			inspector.ErrExpired, inspector.ErrTooManyReads, inspector.ErrDropped,
			inspector.ErrReplayConflict, inspector.ErrNoAuditCapacity:
			return true
		default:
			_, ok := leaf.(*inspector.IneligibleError)
			return ok
		}
	})
}

func writeJSON(ctx context.Context, writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	body, err := json.Marshal(value)
	if err != nil || len(body) > inspector.RetrievalMaxBytes {
		if err == nil {
			err = errInspectorResponseTooLarge
		}
		writer.WriteHeader(http.StatusInternalServerError)
		const fallbackBody = `{"schema":"paperboat.inspector/v1","kind":"error","code":"inspector_unavailable"}`
		if written, fallbackErr := io.WriteString(writer, fallbackBody); fallbackErr != nil || written != len(fallbackBody) {
			if fallbackErr == nil {
				fallbackErr = io.ErrShortWrite
			}
			err = errors.Join(err, fallbackErr)
		}
		observeInspectorFailure(ctx, "diagnostic", "delivery", "transport_failed", err)
		return
	}
	writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writer.WriteHeader(status)
	if written, err := writer.Write(body); err != nil || written != len(body) {
		if err == nil {
			err = io.ErrShortWrite
		}
		observeInspectorFailure(ctx, "diagnostic", "delivery", "transport_failed", err)
	}
}

func writeError(ctx context.Context, writer http.ResponseWriter, status int, code string, extra map[string]string) {
	envelope := map[string]any{"schema": SchemaV1, "kind": "error", "code": code}
	for key, value := range extra {
		envelope[key] = value
	}
	writeJSON(ctx, writer, status, envelope)
}

func writeOperationError(ctx context.Context, writer http.ResponseWriter, err error, operation string) {
	status, code, extra := classifyInspectorOperationFailure(ctx, err, operation)
	writeError(ctx, writer, status, code, extra)
}

func classifyInspectorOperationFailure(ctx context.Context, err error, operation string) (int, string, map[string]string) {
	status, code, extra := inspectorStatus(err)
	observeInspectorOperationFailure(ctx, operation, err)
	return status, code, extra
}

func inspectorStatus(err error) (int, string, map[string]string) {
	if err == nil {
		return http.StatusOK, "", nil
	}
	if isUpstreamAuthorityError(err) {
		return http.StatusServiceUnavailable, "inspector_unavailable", nil
	}
	status, code, reason, mapped := inspectorStatusLeaves(err)
	if !mapped {
		return http.StatusInternalServerError, "inspector_unavailable", nil
	}
	if reason != "" {
		return status, code, map[string]string{"reason": reason}
	}
	return status, code, nil
}

func inspectorStatusLeaves(err error) (int, string, string, bool) {
	selectedStatus, selectedCode, selectedReason := 0, "", ""
	matched := allErrorLeavesMatch(err, func(leaf error) bool {
		status, code, reason, ok := inspectorStatusLeaf(leaf)
		if !ok {
			return false
		}
		if selectedCode == "" {
			selectedStatus, selectedCode, selectedReason = status, code, reason
			return true
		}
		return selectedStatus == status && selectedCode == code && selectedReason == reason
	})
	return selectedStatus, selectedCode, selectedReason, matched
}

func inspectorStatusLeaf(err error) (int, string, string, bool) {
	switch err {
	case ErrUpstream:
		return http.StatusServiceUnavailable, "inspector_unavailable", "", true
	case ErrInvalid, inspector.ErrInvalid:
		return http.StatusBadRequest, "invalid_inspector_request", "", true
	case inspector.ErrDisabled:
		return http.StatusNotFound, "inspector_not_enabled", "", true
	case inspector.ErrForbidden, ErrDenied:
		return http.StatusForbidden, "inspector_forbidden", "", true
	case inspector.ErrStaleAuthority:
		return http.StatusUnauthorized, "inspector_authority_stale", "", true
	case inspector.ErrStaleGeneration:
		return http.StatusConflict, "inspector_generation_stale", "", true
	case inspector.ErrNotFound:
		return http.StatusNotFound, "inspector_not_found", "", true
	case inspector.ErrExpired:
		return http.StatusGone, "inspector_expired", "", true
	case inspector.ErrReplayConflict:
		return http.StatusConflict, "inspector_replay_conflict", "", true
	case inspector.ErrTooManyReads:
		return http.StatusTooManyRequests, "inspector_busy", "", true
	case inspector.ErrNoAuditCapacity:
		return http.StatusServiceUnavailable, "inspector_audit_unavailable", "", true
	case inspector.ErrAmbiguousReplay:
		return http.StatusConflict, "inspector_replay_ambiguous", "", true
	case inspector.ErrDropped:
		return http.StatusServiceUnavailable, "inspector_over_budget", "", true
	default:
		if ineligible, ok := err.(*inspector.IneligibleError); ok && ineligible != nil {
			return http.StatusUnprocessableEntity, "inspector_replay_ineligible", ineligible.Reason, true
		}
		return 0, "", "", false
	}
}

func decodeStrict(body io.Reader, out any) error {
	if body == nil {
		return ErrInvalid
	}
	raw, err := boundedread.All(body, maxRequestBytes)
	if err != nil {
		return ErrInvalid
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return ErrInvalid
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ErrInvalid
	}
	return nil
}

type policyRequest struct {
	ResourceKind        string `json:"resource_kind"`
	ResourceID          string `json:"resource_id"`
	RouteID             string `json:"route_id"`
	Enabled             bool   `json:"enabled"`
	CaptureRequestBody  bool   `json:"capture_request_body"`
	CaptureResponseBody bool   `json:"capture_response_body"`
	CaptureRaw          bool   `json:"capture_raw"`
}

type replayHTTPRequest struct {
	ResourceKind   string `json:"resource_kind"`
	ResourceID     string `json:"resource_id"`
	RouteID        string `json:"route_id"`
	CaptureID      string `json:"capture_id"`
	IdempotencyKey string `json:"idempotency_key"`
	// Edit changes the captured request before it is sent; what it leaves out stays as captured.
	Edit *replayEditWire `json:"edit,omitempty"`
}

type replayEditWire struct {
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	// Headers replaces the named headers; an empty list removes one.
	Headers map[string][]string `json:"headers,omitempty"`
	Body    *string             `json:"body,omitempty"`
}

func (e *replayEditWire) edit() *inspector.ReplayEdit {
	if e == nil {
		return nil
	}
	edit := &inspector.ReplayEdit{Method: e.Method, Path: e.Path, Headers: e.Headers}
	if e.Body != nil {
		body := []byte(*e.Body)
		edit.Body = &body
	}
	return edit
}

type recordWire struct {
	Schema            string      `json:"schema"`
	Kind              string      `json:"kind"`
	ID                string      `json:"id"`
	ResourceID        string      `json:"resource_id"`
	ResourceGen       uint64      `json:"resource_generation"`
	RouteGen          uint64      `json:"route_generation"`
	TargetGen         uint64      `json:"target_generation"`
	Method            string      `json:"method"`
	URL               string      `json:"url"`
	URLTruncated      bool        `json:"url_truncated"`
	RequestHeaders    http.Header `json:"request_headers"`
	ResponseHeaders   http.Header `json:"response_headers"`
	HeadersTruncated  bool        `json:"headers_truncated"`
	RequestBody       string      `json:"request_body,omitempty"`
	RequestBodyEnc    string      `json:"request_body_encoding,omitempty"`
	RequestBodyState  string      `json:"request_body_state"`
	ResponseBody      string      `json:"response_body,omitempty"`
	ResponseBodyEnc   string      `json:"response_body_encoding,omitempty"`
	ResponseBodyState string      `json:"response_body_state"`
	ResponseStatus    int         `json:"response_status"`
	ErrorCode         string      `json:"error_code"`
	State             string      `json:"state"`
	ReplayIneligible  string      `json:"replay_ineligible,omitempty"`
	ReplayOf          string      `json:"replay_of,omitempty"`
	RequestBytes      int64       `json:"request_bytes"`
	ResponseBytes     int64       `json:"response_bytes"`
	StartedAt         time.Time   `json:"started_at"`
	RespondedAt       *time.Time  `json:"responded_at,omitempty"`
	FinishedAt        time.Time   `json:"finished_at"`
	// Cut: the answer was still running when it was recorded.
	Cut bool `json:"cut,omitempty"`
}

// wireBody sends text as is and any other bytes (binary, non-UTF-8 charsets) as
// base64, labelled by the encoding field, so JSON never alters them.
func wireBody(body []byte) (string, string) {
	if len(body) == 0 || inspector.TextBody(body) {
		return string(body), ""
	}
	return base64.StdEncoding.EncodeToString(body), "base64"
}

func wireRecord(record inspector.Record) recordWire {
	requestBody, requestEnc := wireBody(record.RequestBody)
	responseBody, responseEnc := wireBody(record.ResponseBody)
	var respondedAt *time.Time
	if !record.RespondedAt.IsZero() {
		respondedAt = &record.RespondedAt
	}
	return recordWire{
		Schema: SchemaV1, Kind: "capture",
		ID: record.ID, ResourceID: record.ResourceID,
		ResourceGen: record.ResourceGeneration, RouteGen: record.RouteGeneration, TargetGen: record.TargetGeneration,
		Method: record.Method, URL: record.URL, URLTruncated: record.URLTruncated,
		RequestHeaders: record.RequestHeaders, ResponseHeaders: record.ResponseHeaders,
		HeadersTruncated: record.HeadersTruncated,
		RequestBody:      requestBody, RequestBodyEnc: requestEnc, RequestBodyState: string(record.RequestBodyState),
		ResponseBody: responseBody, ResponseBodyEnc: responseEnc, ResponseBodyState: string(record.ResponseBodyState),
		ResponseStatus: record.ResponseStatus, ErrorCode: record.ErrorCode,
		State: string(record.State), ReplayIneligible: record.ReplayIneligible, ReplayOf: record.ReplayOf,
		RequestBytes: record.RequestBytes, ResponseBytes: record.ResponseBytes,
		StartedAt: record.StartedAt, RespondedAt: respondedAt, FinishedAt: record.FinishedAt, Cut: record.Cut,
	}
}

// ServeHTTP routes the daemon-local inspector API. Every route requires
// literal loopback and a server-minted grant token; the daemon owner token is
// never accepted here.
func (s *Service) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if !loopbackOnly(request) {
		writeError(requestContext(request), writer, http.StatusUnauthorized, "inspector_unauthorized", nil)
		return
	}
	s.ServeAuthenticatedHTTP(writer, request)
}

// ServeAuthenticatedHTTP is mounted only by the dedicated authenticated native
// and connector inspector stream adapters. It never accepts an origin target;
// every operation still resolves the exact inspector grant at the control plane.
func (s *Service) ServeAuthenticatedHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	if s == nil || s.store == nil || s.authorize == nil || request == nil {
		writeError(requestContext(request), writer, http.StatusUnauthorized, "inspector_unauthorized", nil)
		return
	}
	if _, ok := s.authorized(request); !ok {
		writeError(requestContext(request), writer, http.StatusUnauthorized, "inspector_unauthorized", nil)
		return
	}
	if request.Method == http.MethodGet {
		select {
		case s.reads <- struct{}{}:
			defer func() { <-s.reads }()
		default:
			writeError(requestContext(request), writer, http.StatusTooManyRequests, "inspector_busy", nil)
			return
		}
		// Keep the read slot until the bounded response has been written, not
		// merely until the in-memory store has produced its copy.
		controller := http.NewResponseController(writer)
		_ = controller.SetWriteDeadline(time.Now().Add(inspector.SlowReadTimeout))
		defer controller.SetWriteDeadline(time.Time{})
	}
	path := strings.Trim(strings.TrimPrefix(request.URL.Path, "/v1/inspector"), "/")
	switch {
	case request.Method == http.MethodPut && path == "policy":
		s.handlePolicy(writer, request)
	case request.Method == http.MethodGet && path == "records":
		s.handleList(writer, request)
	case request.Method == http.MethodGet && strings.HasPrefix(path, "records/"):
		s.handleGet(writer, request, strings.TrimPrefix(path, "records/"))
	case request.Method == http.MethodPost && path == "replay":
		s.handleReplay(writer, request)
	case request.Method == http.MethodDelete && path == "records":
		s.handlePurge(writer, request)
	case request.Method == http.MethodGet && path == "audit":
		s.handleAudit(writer, request)
	default:
		writeError(requestContext(request), writer, http.StatusNotFound, "inspector_not_found", nil)
	}
}

type principalKey struct{}

type principalBinding struct {
	principal string
	mismatch  atomic.Bool
}

// ServeForPrincipal serves like ServeAuthenticatedHTTP for a caller already
// authenticated as principal (the console inspector channel). Every grant
// must resolve to that principal; it reports whether a grant was refused
// because it belongs to someone else.
func (s *Service) ServeForPrincipal(principal string, writer http.ResponseWriter, request *http.Request) (mismatch bool) {
	if principal == "" || request == nil {
		writeError(requestContext(request), writer, http.StatusUnauthorized, "inspector_unauthorized", nil)
		return false
	}
	binding := &principalBinding{principal: principal}
	s.ServeAuthenticatedHTTP(writer, request.WithContext(context.WithValue(request.Context(), principalKey{}, binding)))
	return binding.mismatch.Load()
}

func validQueryResource(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 {
		return false
	}
	for _, r := range value {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func (s *Service) handlePolicy(writer http.ResponseWriter, request *http.Request) {
	var body policyRequest
	if err := decodeStrict(request.Body, &body); err != nil {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	if !validQueryResource(body.ResourceID) {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	// Capture-policy changes require the replay action: they control future
	// replayability and destroy nothing by themselves, but only replay
	// grantees and the owner may reshape collection.
	credential, err := s.authorizeOp(request.Context(), request, body.ResourceKind, body.ResourceID, body.RouteID, inspector.ActionReplay)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "inspector_authorization")
		return
	}
	policy := inspector.ResourcePolicy{
		Enabled: body.Enabled, CaptureRequestBody: body.CaptureRequestBody,
		CaptureResponseBody: body.CaptureResponseBody, CaptureRaw: body.CaptureRaw,
		ResourceGeneration: credential.ResourceGeneration,
		RouteGeneration:    credential.RouteGeneration,
		TargetGeneration:   credential.TargetGeneration,
	}
	if err := s.store.SetPolicy(body.RouteID, policy); err != nil {
		writeOperationError(requestContext(request), writer, err, "diagnostic")
		return
	}
	writeJSON(requestContext(request), writer, http.StatusOK, map[string]any{"schema": SchemaV1, "kind": "policy", "resource_id": body.ResourceID, "enabled": body.Enabled})
}

// authorizeOp verifies the caller's grant token against live server authority
// for one exact resource/route/action and returns the store credential for
// that action. Generations and freshness come from the server decision; the
// daemon never mints authority locally.
func (s *Service) authorizeOp(ctx context.Context, request *http.Request, kind, resource, route string, action inspector.Action) (inspector.Credential, error) {
	if s == nil || s.authorize == nil {
		return inspector.Credential{}, ErrUpstream
	}
	if kind != "preview" && kind != "tunnel" {
		return inspector.Credential{}, ErrInvalid
	}
	if !validQueryResource(resource) || !validQueryResource(route) {
		return inspector.Credential{}, ErrInvalid
	}
	if kind == "preview" && route != resource {
		return inspector.Credential{}, ErrInvalid
	}
	token, ok := s.authorized(request)
	if !ok {
		return inspector.Credential{}, ErrDenied
	}
	decision, err := s.authorize(ctx, token, kind, resource, route, string(action))
	if err != nil {
		if !expectedAuthorityOutcome(err) {
			err = unexpectedAuthorityFailure(err)
		}
		return inspector.Credential{}, err
	}
	if binding, ok := ctx.Value(principalKey{}).(*principalBinding); ok && decision.Principal != binding.principal {
		binding.mismatch.Store(true)
		return inspector.Credential{}, ErrDenied
	}
	now := s.currentTime()
	if decision.Principal == "" || decision.ResourceKind != kind || decision.ResourceID != resource || decision.RouteID != route ||
		decision.ResourceGeneration == 0 || decision.RouteGeneration == 0 || decision.TargetGeneration == 0 ||
		decision.IssuedAt.IsZero() || decision.ExpiresAt.IsZero() || !decision.ExpiresAt.After(decision.IssuedAt) {
		err := invalidAuthorityDecision()
		return inspector.Credential{}, err
	}
	if !decision.ExpiresAt.After(now) || now.Sub(decision.IssuedAt) > inspector.AuthorityFreshness {
		return inspector.Credential{}, ErrDenied
	}
	return inspector.Credential{
		PrincipalID:        decision.Principal,
		Action:             action,
		ResourceID:         route,
		ResourceGeneration: decision.ResourceGeneration,
		RouteGeneration:    decision.RouteGeneration,
		TargetGeneration:   decision.TargetGeneration,
		AuthorityReadAt:    decision.IssuedAt,
		ExpiresAt:          decision.ExpiresAt,
	}, nil
}

func (s *Service) handleList(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	kind := strings.TrimSpace(query.Get("kind"))
	resourceID := strings.TrimSpace(query.Get("resource"))
	routeID := strings.TrimSpace(query.Get("route"))
	cursor := query.Get("cursor")
	limit := 20
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > inspector.RetrievalMaxRecords {
			writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
			return
		}
		limit = value
	}
	var least inspector.MinSizes
	for name, size := range map[string]*int64{"min_request_bytes": &least.Request, "min_response_bytes": &least.Response} {
		if raw := strings.TrimSpace(query.Get(name)); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 0 {
				writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
				return
			}
			*size = value
		}
	}
	if len(cursor) > 256 || strings.ContainsAny(cursor, "\x00\r\n") {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	credential, err := s.authorizeOp(request.Context(), request, kind, resourceID, routeID, inspector.ActionInspect)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "inspector_authorization")
		return
	}
	page, err := s.store.ListFrom(request.Context(), credential, cursor, limit, least)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "diagnostic")
		return
	}
	records := make([]recordWire, 0, len(page.Records))
	// Store accounting includes retained raw bytes, while JSON display expands
	// escaped body/header text. Enforce the wire budget on encoded records so
	// a valid store page cannot turn into a 500 during serialization.
	envelope := map[string]any{"schema": SchemaV1, "kind": "capture_page", "resource_id": resourceID, "records": []recordWire{}, "next_cursor": strings.Repeat("x", 256),
		"open": page.Open, "missed": page.Missed, "enabled": page.Enabled, "bodies": page.Bodies, "raw": page.Raw}
	base, err := json.Marshal(envelope)
	if err != nil {
		observeInspectorFailure(requestContext(request), "diagnostic", "delivery", "transport_failed", err)
		writeError(requestContext(request), writer, http.StatusInternalServerError, "inspector_unavailable", nil)
		return
	}
	wireBytes := len(base)
	for _, record := range page.Records {
		wire := wireRecord(record)
		encoded, err := json.Marshal(wire)
		if err != nil {
			observeInspectorFailure(requestContext(request), "diagnostic", "delivery", "transport_failed", err)
			writeError(requestContext(request), writer, http.StatusInternalServerError, "inspector_unavailable", nil)
			return
		}
		if wireBytes+len(encoded)+1 > inspector.RetrievalMaxBytes {
			if len(records) == 0 {
				observeInspectorFailure(requestContext(request), "diagnostic", "delivery", "transport_failed", errInspectorResponseTooLarge)
				writeError(requestContext(request), writer, http.StatusInternalServerError, "inspector_unavailable", nil)
				return
			}
			page.NextCursor = records[len(records)-1].ID
			break
		}
		wireBytes += len(encoded) + 1
		records = append(records, wire)
	}
	envelope["records"], envelope["next_cursor"] = records, page.NextCursor
	writeJSON(requestContext(request), writer, http.StatusOK, envelope)
}

func (s *Service) handleGet(writer http.ResponseWriter, request *http.Request, id string) {
	query := request.URL.Query()
	kind := strings.TrimSpace(query.Get("kind"))
	resourceID := strings.TrimSpace(query.Get("resource"))
	routeID := strings.TrimSpace(query.Get("route"))
	if strings.TrimSpace(id) == "" || len(id) > 256 || strings.ContainsAny(id, "\x00\r\n/") {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	credential, err := s.authorizeOp(request.Context(), request, kind, resourceID, routeID, inspector.ActionInspect)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "inspector_authorization")
		return
	}
	record, err := s.store.Get(request.Context(), credential, id)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "diagnostic")
		return
	}
	writeJSON(requestContext(request), writer, http.StatusOK, wireRecord(record))
}

func (s *Service) handleReplay(writer http.ResponseWriter, request *http.Request) {
	var body replayHTTPRequest
	if err := decodeStrict(request.Body, &body); err != nil {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	if strings.TrimSpace(body.CaptureID) == "" || len(body.CaptureID) > 256 {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	credential, err := s.authorizeOp(request.Context(), request, body.ResourceKind, body.ResourceID, body.RouteID, inspector.ActionReplay)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "inspector_authorization")
		return
	}
	replayReq := inspector.ReplayRequest{
		PrincipalID:        credential.PrincipalID,
		ResourceID:         credential.ResourceID,
		CaptureID:          body.CaptureID,
		ResourceGeneration: credential.ResourceGeneration,
		RouteGeneration:    credential.RouteGeneration,
		TargetGeneration:   credential.TargetGeneration,
		IdempotencyKey:     strings.TrimSpace(body.IdempotencyKey),
		Edit:               body.Edit.edit(),
		AuthorityReadAt:    credential.AuthorityReadAt,
		ExpiresAt:          credential.ExpiresAt,
	}
	if replayReq.IdempotencyKey == "" {
		writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
		return
	}
	result, err, found := s.manager.Lookup(request.Context(), replayReq)
	if !found {
		binding, ok := s.registry.Current(credential.ResourceID, s.currentTime())
		if !ok {
			writeError(requestContext(request), writer, http.StatusGone, "inspector_expired", nil)
			return
		}
		if binding.ResourceGeneration != credential.ResourceGeneration || binding.RouteGeneration != credential.RouteGeneration || binding.TargetGeneration != credential.TargetGeneration {
			writeError(requestContext(request), writer, http.StatusConflict, "inspector_generation_stale", nil)
			return
		}
		replayReq.PathPrefix = binding.PathPrefix
		if binding.ExpiresAt.Before(replayReq.ExpiresAt) {
			replayReq.ExpiresAt = binding.ExpiresAt
		}
		lease, admitErr := s.registry.Admit(request.Context(), credential.ResourceID, binding)
		if admitErr != nil {
			writeError(requestContext(request), writer, http.StatusGone, "inspector_expired", nil)
			return
		}
		defer lease.Close()
		result, err = s.manager.Replay(lease.Context(), replayReq, binding.Forward)
	}
	envelope := map[string]any{
		"schema": SchemaV1, "kind": "replay",
		"operation_id": result.OperationID, "capture_id": result.CaptureID, "resource_id": result.ResourceID,
		"method": result.Method, "url": result.URL, "request_body_state": string(result.RequestBodyState),
		"response_status": result.ResponseStatus, "response_body_state": string(result.ResponseBodyState),
		"replay_record_id": result.ReplayRecordID, "side_effects": result.SideEffects,
		"started_at": result.StartedAt, "finished_at": result.FinishedAt, "error_code": result.ErrorCode,
	}
	if err != nil {
		status, code, extra := classifyInspectorOperationFailure(requestContext(request), err, "diagnostic")
		if extra == nil {
			extra = map[string]string{}
		}
		envelope["code"] = code
		for key, value := range extra {
			envelope[key] = value
		}
		if result.OperationID != "" {
			writeJSON(requestContext(request), writer, status, envelope)
			return
		}
		writeError(requestContext(request), writer, status, code, extra)
		return
	}
	writeJSON(requestContext(request), writer, http.StatusOK, envelope)
}

func (s *Service) handlePurge(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	kind := strings.TrimSpace(query.Get("kind"))
	resourceID := strings.TrimSpace(query.Get("resource"))
	routeID := strings.TrimSpace(query.Get("route"))
	credential, err := s.authorizeOp(request.Context(), request, kind, resourceID, routeID, inspector.ActionReplay)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "inspector_authorization")
		return
	}
	// The replay target stays registered: it follows the running tunnel or preview, not its captures.
	if err := s.store.Forget(credential.ResourceID); err != nil {
		writeOperationError(requestContext(request), writer, err, "diagnostic")
		return
	}
	writeJSON(requestContext(request), writer, http.StatusOK, map[string]any{"schema": SchemaV1, "kind": "purged", "resource_id": resourceID})
}

func (s *Service) handleAudit(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	kind := strings.TrimSpace(query.Get("kind"))
	resourceID := strings.TrimSpace(query.Get("resource"))
	routeID := strings.TrimSpace(query.Get("route"))
	limit := 20
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 100 {
			writeError(requestContext(request), writer, http.StatusBadRequest, "invalid_inspector_request", nil)
			return
		}
		limit = value
	}
	credential, err := s.authorizeOp(request.Context(), request, kind, resourceID, routeID, inspector.ActionInspect)
	if err != nil {
		writeOperationError(requestContext(request), writer, err, "inspector_authorization")
		return
	}
	entries := s.manager.Audit()
	kept := make([]inspector.AuditEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.ResourceID == credential.ResourceID {
			kept = append(kept, entry)
		}
	}
	if len(kept) > limit {
		kept = kept[len(kept)-limit:]
	}
	writeJSON(requestContext(request), writer, http.StatusOK, map[string]any{"schema": SchemaV1, "kind": "audit_page", "entries": kept})
}
