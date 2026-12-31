package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/carrierauth"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

type ErrorResponse struct {
	Error APIError `json:"error"`
}

type APIError struct {
	SupportReference string         `json:"support_reference,omitempty"`
	Schema           string         `json:"schema,omitempty"`
	Kind             string         `json:"kind,omitempty"`
	Code             string         `json:"code"`
	Component        string         `json:"component,omitempty"`
	Message          string         `json:"message"`
	Outcome          string         `json:"outcome,omitempty"`
	Retryable        *bool          `json:"retryable,omitempty"`
	RetryAt          *time.Time     `json:"retry_at,omitempty"`
	RepairAction     string         `json:"repair_action,omitempty"`
	RequestID        string         `json:"request_id"`
	CorrelationID    string         `json:"correlation_id,omitempty"`
	Details          map[string]any `json:"details,omitempty"`
}

type SuccessResponse struct {
	Data any `json:"data"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if payload == nil {
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	_ = json.NewEncoder(w).Encode(emptyLists(reflect.ValueOf(payload)).Interface())
}

var jsonMarshaler = reflect.TypeFor[json.Marshaler]()

// emptyLists returns v with every nil slice inside it (struct fields, map values, elements, behind pointers and
// interfaces) replaced by an empty one: a list in an API response is [], never null (a nil items slice crashed the
// console's machine page). Values with their own JSON encoding and byte slices are left as they are.
func emptyLists(v reflect.Value) reflect.Value {
	if !v.IsValid() || v.Type().Implements(jsonMarshaler) {
		return v
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		inner := emptyLists(v.Elem())
		out := reflect.New(v.Type()).Elem()
		out.Set(inner)
		return out
	case reflect.Pointer:
		if v.IsNil() || v.Type().Elem().Implements(jsonMarshaler) {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(emptyLists(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(emptyLists(v.Field(i)))
			}
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), emptyLists(it.Value()))
		}
		return out
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return v
		}
		if v.IsNil() {
			return reflect.MakeSlice(v.Type(), 0, 0)
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(emptyLists(v.Index(i)))
		}
		return out
	}
	return v
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, causes ...error) {
	writeErrorDetails(w, r, status, code, message, map[string]any{}, causes...)
}

// writeMachineProofFailure keeps rejected proofs distinct from verifier
// outages. Proof verifiers use ErrHelperProof (or the attachment contract's
// ErrUnauthorized) only for invalid credentials; database and operational
// failures retain their original cause and produce an actionable 503.
func writeMachineProofFailure(w http.ResponseWriter, r *http.Request, err error, rejectedCode, rejectedMessage string) {
	if writeClockSkew(w, r, err) {
		return
	}
	if machineProofRejected(err) {
		if reason := controlplane.ProofRejectionReason(err); reason != "" {
			// A fixed reason code (no credential or request content) names the check that refused it.
			serverdiagnostics.LoggerWithRequest(r.Context(), slog.Default()).WarnContext(r.Context(), "machine proof rejected", "reason", reason, "route", r.Pattern)
		}
		logHTTPRejection(r, http.StatusUnauthorized, rejectedCode, err)
		writeError(w, r, http.StatusUnauthorized, rejectedCode, rejectedMessage)
		return
	}
	writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Machine authorization is temporarily unavailable.", err)
}

func machineProofRejected(err error) bool {
	return pureMachineProofDenials(err)
}

const (
	maxMachineProofErrorDepth = 8
	maxMachineProofErrorNodes = 16
)

// A verifier error is an expected rejection only when its complete, bounded
// unwrap tree consists of the known credential-denial sentinels. A joined
// database or other unknown failure must remain operationally visible.
func pureMachineProofDenials(err error) (rejected bool) {
	defer func() {
		if recover() != nil {
			rejected = false
		}
	}()
	if err == nil {
		return false
	}
	nodes, matched := 0, false
	var visit func(error, int) bool
	visit = func(current error, depth int) bool {
		if current == nil || depth >= maxMachineProofErrorDepth || nodes >= maxMachineProofErrorNodes {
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
			child := wrapped.Unwrap()
			return child != nil && visit(child, depth+1)
		}
		if _, ok := current.(controlplane.ProofRejection); ok {
			matched = true
			return true
		}
		if !typ.Comparable() {
			return false
		}
		if typ == reflect.TypeOf(controlplane.ErrHelperProof) && current == controlplane.ErrHelperProof || typ == reflect.TypeOf(carrierauth.ErrUnauthorized) && current == carrierauth.ErrUnauthorized {
			matched = true
			return true
		}
		return false
	}
	rejected = visit(err, 0) && matched
	return rejected
}

func writeTunnelMachineProofFailure(w http.ResponseWriter, r *http.Request, err error) {
	if writeClockSkew(w, r, err) {
		return
	}
	if machineNotActive(err) { // final: the machine stops asking
		logHTTPRejection(r, http.StatusUnauthorized, "machine_not_active", err)
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_not_active", "This machine was removed from Paperboat.", "unchanged", false, "run_on_authorized_host")
		return
	}
	if machineProofRejected(err) {
		logHTTPRejection(r, http.StatusUnauthorized, "machine_identity_invalid", err)
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return
	}
	writeTunnelAPIError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Machine authorization is temporarily unavailable.", "unchanged", true, "retry", err)
}

func writeErrorDetails(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any, causes ...error) {
	// An API token's scope or a recipe's reach refusal can come out of any machine authorization;
	// every handler reports it the same way.
	for _, cause := range causes {
		if errors.Is(cause, auth.ErrOutsideTokenScope) {
			status, code, message, causes = http.StatusForbidden, "outside_token_scope", "This API token's scope does not cover this machine action.", nil
			break
		}
		if errors.Is(cause, auth.ErrOutsideReach) {
			status, code, message, causes = http.StatusForbidden, "outside_recipe_reach", "This machine’s recipe doesn’t allow that action on that machine. Add it to `reach` in the recipe file and run `pb recipe update -f <file>`.", nil
			break
		}
	}
	if status == http.StatusForbidden {
		noteRefusal(r, code)
	}
	if refusal := phoneRefusal(r, status, code); refusal != "" {
		status, code, message = http.StatusConflict, "machine_is_an_app", refusal
	}
	if yes, team := ssoRefusal(r, status, code, causes...); yes {
		status, causes = http.StatusForbidden, nil
		code, message, details = ssoAnswer(r, team)
	}
	if busy := saturation(r, causes); status == http.StatusInternalServerError && busy != "" {
		status, code, message = http.StatusServiceUnavailable, busy, "The service is busy right now. Retry in a few seconds."
		w.Header().Set("Retry-After", busyRetryAfter)
	}
	httpaccess.NoteCode(r.Context(), code)
	if status == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "" {
		// Every 429 says when to come back, so a client backs off instead of guessing (RFC 9110 §10.2.3).
		w.Header().Set("Retry-After", defaultRetryAfter)
	}
	captureSupportFailure(r, status, code, sentry.NewStacktrace(), causes...)
	if holder, ok := r.Context().Value(refusalCodeKey{}).(*string); ok {
		*holder = code
	}
	if status >= 400 && status < 500 && !quietRefusal(r) {
		recordSupportRejection(r, status, code, causes...)
	}
	writeJSON(w, status, ErrorResponse{Error: APIError{
		SupportReference: supportReference(r.Context()),
		Code:             code,
		Message:          message,
		RequestID:        requestIDFromContext(r.Context()),
		CorrelationID:    serverdiagnostics.CorrelationID(r.Context()),
		Details:          details,
	}})
}

// writeClockSkew answers a correctly signed proof made with a clock outside the window. It is not a
// 401: the machine is still signed in; it must correct its clock (Date and details.server_time).
func writeClockSkew(w http.ResponseWriter, r *http.Request, err error) bool {
	if !machineProofRejected(err) || !errors.Is(err, controlplane.ErrClockSkew) {
		return false
	}
	logHTTPRejection(r, http.StatusBadRequest, "clock_skew", err)
	writeClockSkewAnswer(w, r)
	return true
}

// writeClockSkewAnswer is the one clock_skew answer every machine-proof verifier gives (F21-02).
func writeClockSkewAnswer(w http.ResponseWriter, r *http.Request) {
	writeErrorDetails(w, r, http.StatusBadRequest, "clock_skew", "This machine's clock is off by more than a minute. Correct the system time; Paperboat retries with the server's time.",
		map[string]any{"server_time": time.Now().UTC().Format(time.RFC3339), "allowed_skew_seconds": int(controlplane.ProofClockWindow / time.Second)})
}

// busyRetryAfter is the Retry-After of a busy answer, in seconds: about one lock or acquire bound.
const busyRetryAfter = "2"

// saturation names a failure that is the service being saturated rather than broken (F21-03), or "":
// database_busy for a lock wait past lock_timeout (55P03), a statement past statement_timeout or cancelled
// (57014), no free server connection (53300) or a serialization race/deadlock that outlived its replays
// (40001, 40P01), or a database that is shutting down or restarting (57P01-57P03, a failed connection attempt, a
// connection lost under the work: db.ErrConnectionLost);
// service_busy for a deadline that ended inside the request while
// the request itself was still live (the request pool's acquire bound, or a bounded call to another service).
// The request's own deadline is answered by the timeout middleware instead.
func saturation(r *http.Request, causes []error) string {
	for _, cause := range causes {
		var pg *pgconn.PgError
		if errors.As(cause, &pg) && (pg.Code == "55P03" || pg.Code == "57014" || pg.Code == "53300" || pg.Code == "40001" || pg.Code == "40P01" ||
			pg.Code == "57P01" || pg.Code == "57P02" || pg.Code == "57P03") {
			return "database_busy"
		}
		// A database that is restarting or not yet accepting connections (ECONNREFUSED/ECONNRESET while connecting).
		var connect *pgconn.ConnectError
		if errors.As(cause, &connect) || errors.Is(cause, db.ErrConnectionLost) {
			return "database_busy"
		}
	}
	for _, cause := range causes {
		if errors.Is(cause, context.DeadlineExceeded) && r.Context().Err() == nil {
			return "service_busy"
		}
	}
	return ""
}
