package privateaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/canonicaljson"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/previewattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

const AuthorizePath = "/v1/edge/private-access/authorize"

type EdgeVerifier interface {
	VerifyEdgeRequest(context.Context, *http.Request, []byte) (EdgeIdentity, error)
}

// PreviewEdgeVerifierAdapter allows the canonical preview edge verifier to be
// reused for private access without introducing a second edge credential.
type PreviewEdgeVerifierAdapter struct {
	Verifier previewattachment.PreviewEdgeRequestVerifier
}

func (a PreviewEdgeVerifierAdapter) VerifyEdgeRequest(ctx context.Context, r *http.Request, body []byte) (EdgeIdentity, error) {
	if a.Verifier == nil {
		return EdgeIdentity{}, ErrIdentityUnavailable
	}
	identity, err := a.Verifier.VerifyPreviewEdgeRequest(ctx, r, body)
	if err != nil {
		return EdgeIdentity{}, err
	}
	return EdgeIdentity{NodeID: identity.NodeID, ProcessEpoch: identity.ProcessEpoch}, nil
}

type HTTPHandler struct {
	service *Service
	edge    EdgeVerifier
}

func NewHTTPHandler(service *Service, edge EdgeVerifier) (*HTTPHandler, error) {
	if service == nil || edge == nil {
		return nil, fmt.Errorf("%w: private access HTTP dependencies are incomplete", ErrInvalid)
	}
	return &HTTPHandler{service: service, edge: edge}, nil
}

func (h *HTTPHandler) Register(mux *http.ServeMux) error {
	if h == nil || mux == nil {
		return fmt.Errorf("%w: private access HTTP handler or mux is nil", ErrInvalid)
	}
	mux.Handle("POST "+AuthorizePath, h)
	return nil
}

func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.service == nil || h.edge == nil {
		capturePrivateAccessFailure(requestContext(r), http.StatusServiceUnavailable, "authorization_unavailable", ErrIdentityUnavailable, false)
		writeHTTPError(requestContext(r), w, http.StatusServiceUnavailable, "private_access_unavailable", "Private access is unavailable.", true)
		return
	}
	if r == nil || r.Method != http.MethodPost || r.URL == nil || strings.TrimSuffix(r.URL.Path, "/") != AuthorizePath {
		writeHTTPError(requestContext(r), w, http.StatusMethodNotAllowed, "method_not_allowed", "Private access authorization requires POST.", false)
		return
	}
	contentTypes := r.Header.Values("Content-Type")
	if len(contentTypes) != 1 || contentTypes[0] != "application/json" {
		writeHTTPError(requestContext(r), w, http.StatusUnsupportedMediaType, "content_type_required", "Private access authorization requires application/json.", false)
		return
	}
	raw, err := readBody(r)
	if err != nil {
		writeBodyReadError(w, r, err, "authorization_unavailable", "Private access authorization request is invalid.")
		return
	}
	edgeIdentity, err := h.edge.VerifyEdgeRequest(r.Context(), r, raw)
	if err != nil {
		if !pureExpectedPrivateAccessError(err, previewattachment.ErrUnauthorized) {
			capturePrivateAccessFailure(r.Context(), http.StatusServiceUnavailable, "authorization_unavailable", err, false)
			writeHTTPError(requestContext(r), w, http.StatusServiceUnavailable, "authorization_unavailable", "Private access authorization is unavailable.", true)
			return
		}
		if auditErr := h.service.recordEdgeIdentityDenial(r.Context()); auditErr != nil {
			capturePrivateAccessFailure(r.Context(), http.StatusServiceUnavailable, "authorization_unavailable", auditErr, false)
			writeHTTPError(requestContext(r), w, http.StatusServiceUnavailable, "authorization_unavailable", "Private access authorization is unavailable.", true)
			return
		}
		capturePrivateAccessFailure(r.Context(), http.StatusUnauthorized, "edge_identity_invalid", err, false)
		writeHTTPError(requestContext(r), w, http.StatusUnauthorized, "edge_identity_invalid", "The edge identity could not be verified.", false)
		return
	}
	request, err := decodeRequest(raw)
	if err != nil {
		writeHTTPError(requestContext(r), w, http.StatusBadRequest, "invalid_request", "Private access authorization request is invalid.", false)
		return
	}
	grant, err := singleHeader(r.Header, "X-Paperboat-Private-Access-Grant", false)
	if err != nil {
		writeHTTPError(requestContext(r), w, http.StatusUnauthorized, "grant_required", "A signed private access grant is required.", false)
		return
	}
	admittedID, err := singleHeader(r.Header, "X-Paperboat-Admitted-Decision", true)
	if err != nil {
		writeHTTPError(r.Context(), w, http.StatusBadRequest, "invalid_request", "Invalid admitted decision.", false)
		return
	}
	decision, err := h.service.AuthorizeIngress(r.Context(), AuthorizeInput{Request: request, Edge: edgeIdentity, Grant: grant, AdmittedDecisionID: admittedID})
	if err == nil {
		writeDecision(w, r.Context(), decision, nil)
		return
	}
	if denied, ok := privateAccessDenial(err); ok {
		status := deniedHTTPStatus(denied)
		if denied.DiagnosticCause() != nil {
			status = http.StatusServiceUnavailable
		}
		if status >= http.StatusInternalServerError {
			capturePrivateAccessDenial(r.Context(), status, denied)
		}
		writeDecision(w, r.Context(), decision, denied)
		return
	}
	if pureExpectedPrivateAccessError(err, ErrIdempotencyConflict) {
		writeHTTPError(requestContext(r), w, http.StatusConflict, "idempotency_conflict", "The authorization retry does not match the original request.", false)
		return
	}
	capturePrivateAccessFailure(r.Context(), http.StatusServiceUnavailable, "authorization_unavailable", err, false)
	writeHTTPError(requestContext(r), w, http.StatusServiceUnavailable, "authorization_unavailable", "Private access authorization is unavailable.", true)
}

func deniedHTTPStatus(denied *DeniedError) int {
	if denied == nil {
		return http.StatusServiceUnavailable
	}
	return statusForDenied(denied.Reason)
}

func capturePrivateAccessDenial(ctx context.Context, status int, denied *DeniedError) {
	if denied == nil {
		return
	}
	code := privateAccessFailureCode(status)
	if cause := denied.DiagnosticCause(); cause != nil {
		capturePrivateAccessFailure(ctx, status, code, cause, false)
		return
	}
	expectedRetryable := denied.Reason == ReasonRoutePaused || denied.Reason == ReasonRateLimited
	capturePrivateAccessFailure(ctx, status, code, denied, expectedRetryable)
}

func privateAccessFailureCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "machine_identity_invalid"
	case http.StatusForbidden:
		return "forbidden"
	default:
		return "authorization_unavailable"
	}
}

func capturePrivateAccessFailure(ctx context.Context, status int, code string, err error, expectedRetryable bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	var diagnostic error
	if expectedRetryable {
		diagnostic = supportreport.WithExpectedRetryableStatus(status, err)
	} else {
		diagnostic = supportreport.WithDiagnosticStatus(status, err)
	}
	supportreport.CaptureFromContext(ctx, "paperboat-server", "http_edge", "http_handler", code, diagnostic)
}

func requestContext(r *http.Request) context.Context {
	if r == nil || r.Context() == nil {
		return context.Background()
	}
	return r.Context()
}

func writeDecision(w http.ResponseWriter, ctx context.Context, decision Decision, denied *DeniedError) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	status := http.StatusOK
	if denied != nil {
		status = deniedHTTPStatus(denied)
		if denied.DiagnosticCause() != nil {
			status = http.StatusServiceUnavailable
		}
	}
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(decision); err != nil {
		capturePrivateAccessFailure(ctx, status, "authorization_unavailable", err, false)
	}
}

// errorBody is the standard error envelope every API answers with, {"error":{...}}; the request's support reference and
// request id travel in the response headers the request middleware sets.
type errorBody struct {
	Error struct {
		Schema    string         `json:"schema"`
		Kind      string         `json:"kind"`
		Code      string         `json:"code"`
		Message   string         `json:"message"`
		Retryable bool           `json:"retryable"`
		Details   map[string]any `json:"details,omitempty"`
	} `json:"error"`
}

func writeHTTPError(ctx context.Context, w http.ResponseWriter, status int, code, message string, retryable bool) {
	writeHTTPErrorDetails(ctx, w, status, code, message, retryable, nil)
}

func writeHTTPErrorDetails(ctx context.Context, w http.ResponseWriter, status int, code, message string, retryable bool, details map[string]any) {
	httpaccess.NoteCode(ctx, code)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	var body errorBody
	body.Error.Schema, body.Error.Kind, body.Error.Code, body.Error.Message, body.Error.Retryable, body.Error.Details = Schema, "error", code, message, retryable, details
	if err := json.NewEncoder(w).Encode(body); err != nil {
		capturePrivateAccessFailure(ctx, status, "authorization_unavailable", err, false)
	}
}

// clockSkewed reports a correctly signed machine proof made with a clock outside the server's window: the machine is still
// signed in, so it is a 400 clock_skew (with the server's time), not a 401, as every other machine-proof verifier answers.
func clockSkewed(err error) bool {
	return errors.Is(err, controlplane.ErrClockSkew) && pureExpectedPrivateAccessError(err, controlplane.ErrHelperProof)
}

func writeClockSkew(ctx context.Context, w http.ResponseWriter, err error) {
	capturePrivateAccessFailure(ctx, http.StatusBadRequest, "machine_identity_invalid", err, false)
	writeHTTPErrorDetails(ctx, w, http.StatusBadRequest, "clock_skew", "This machine's clock is off by more than a minute. Correct the system time; Paperboat retries with the server's time.", true,
		map[string]any{"server_time": time.Now().UTC().Format(time.RFC3339), "allowed_skew_seconds": int(controlplane.ProofClockWindow / time.Second)})
}

func decodeRequest(raw []byte) (Request, error) {
	if len(raw) == 0 || len(raw) > MaximumRequestBody || canonicaljson.RejectDuplicateFields(raw) != nil {
		return Request{}, ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return Request{}, ErrInvalid
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Request{}, ErrInvalid
	}
	if err := validateRequest(request); err != nil {
		return Request{}, err
	}
	return request, nil
}

func readBody(r *http.Request) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaximumRequestBody+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read request body: %w", ErrIdentityUnavailable, err)
	}
	if len(raw) > MaximumRequestBody {
		return nil, ErrInvalid
	}
	return raw, nil
}

func writeBodyReadError(w http.ResponseWriter, r *http.Request, err error, unavailableCode, invalidMessage string) {
	if err == ErrInvalid {
		writeHTTPError(requestContext(r), w, http.StatusBadRequest, "invalid_request", invalidMessage, false)
		return
	}
	capturePrivateAccessFailure(requestContext(r), http.StatusServiceUnavailable, unavailableCode, err, false)
	writeHTTPError(requestContext(r), w, http.StatusServiceUnavailable, unavailableCode, "Private access authorization is unavailable.", true)
}

func singleHeader(header http.Header, name string, optional bool) (string, error) {
	values := header.Values(name)
	if len(values) == 0 && optional {
		return "", nil
	}
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" || strings.TrimSpace(values[0]) != values[0] || strings.ContainsAny(values[0], "\r\n") {
		return "", ErrInvalid
	}
	return values[0], nil
}
