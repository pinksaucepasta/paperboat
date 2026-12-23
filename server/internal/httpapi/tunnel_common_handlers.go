package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/getsentry/sentry-go"
	"net/http"
	"strings"
	"time"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

type TunnelAPI interface {
	GetOperation(context.Context, tunnelapi.RequestContext, string) (tunnelapi.Operation, error)
	CancelOperation(context.Context, tunnelapi.RequestContext, string) (tunnelapi.Operation, error)
	ListEvents(context.Context, tunnelapi.RequestContext, string, string, string, int) (tunnelapi.EventPage, error)
}

const (
	tunnelEventBatchSize = 100
	tunnelEventPoll      = 2 * time.Second
	tunnelEventHeartbeat = 15 * time.Second
)

// tunnelEventMaxStream bounds one event stream, as every streaming route bounds its own
// lifetime: the client reconnects with Last-Event-ID (the stream sets retry: 2000), so a stream
// held by a server a rollout retired moves to the new one instead of keeping the old one alive.
var tunnelEventMaxStream = 5 * time.Minute

func tunnelOperationGet(service TunnelAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelAPIRequestContext(w, r)
		if !ok {
			return
		}
		operation, err := service.GetOperation(r.Context(), request, r.PathValue("operation_id"))
		if err != nil {
			writeTunnelServiceError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: operation})
	}
}

func tunnelOperationCancel(service TunnelAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelAPIRequestContext(w, r)
		if !ok {
			return
		}
		operation, err := service.CancelOperation(r.Context(), request, r.PathValue("operation_id"))
		if err != nil {
			writeTunnelServiceError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: operation})
	}
}

func tunnelEvents(service TunnelAPI, resourceKind, pathParameter string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, ok := tunnelAPIRequestContext(w, r)
		if !ok {
			return
		}
		resourceID := strings.TrimSpace(r.PathValue(pathParameter))
		cursor, err := tunnelEventCursor(r)
		if err != nil {
			writeTunnelEventError(w, r, err)
			return
		}
		if !acceptsEventStream(r) {
			limit, limitErr := tunnelapi.PageLimit(r.URL.Query().Get("limit"))
			if limitErr != nil {
				writeTunnelEventError(w, r, limitErr)
				return
			}
			page, listErr := service.ListEvents(r.Context(), request, resourceKind, resourceID, cursor, limit)
			if listErr != nil {
				writeTunnelEventError(w, r, listErr)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
			return
		}

		page, err := service.ListEvents(r.Context(), request, resourceKind, resourceID, cursor, tunnelEventBatchSize)
		if err != nil {
			writeTunnelEventError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		if _, err := fmt.Fprint(w, "retry: 2000\n\n"); err != nil {
			return
		}
		controller := http.NewResponseController(w)
		if err := controller.Flush(); err != nil {
			return
		}

		lastHeartbeat := time.Now()
		end := time.NewTimer(tunnelEventMaxStream)
		defer end.Stop()
		for {
			for _, event := range page.Items {
				payload, marshalErr := json.Marshal(event)
				if marshalErr != nil {
					return
				}
				if _, writeErr := fmt.Fprintf(w, "id: %s\ndata: %s\n\n", event.Cursor, payload); writeErr != nil {
					return
				}
				cursor = event.Cursor
			}
			if len(page.Items) > 0 {
				if err := controller.Flush(); err != nil {
					return
				}
				lastHeartbeat = time.Now()
			}
			if page.NextCursor != "" {
				cursor = page.NextCursor
				page, err = service.ListEvents(r.Context(), request, resourceKind, resourceID, cursor, tunnelEventBatchSize)
				if err != nil {
					return
				}
				continue
			}

			timer := time.NewTimer(tunnelEventPoll)
			select {
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-end.C:
				timer.Stop()
				return
			case <-timer.C:
			}
			if time.Since(lastHeartbeat) >= tunnelEventHeartbeat {
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				if err := controller.Flush(); err != nil {
					return
				}
				lastHeartbeat = time.Now()
			}
			page, err = service.ListEvents(r.Context(), request, resourceKind, resourceID, cursor, tunnelEventBatchSize)
			if err != nil {
				return
			}
		}
	}
}

func tunnelEventCursor(r *http.Request) (string, error) {
	queryCursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	lastEventID := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if queryCursor != "" && lastEventID != "" && queryCursor != lastEventID {
		return "", tunnelapi.ErrInvalidCursor
	}
	if queryCursor != "" {
		return queryCursor, nil
	}
	return lastEventID, nil
}

func tunnelAPIRequestContext(w http.ResponseWriter, r *http.Request) (tunnelapi.RequestContext, bool) {
	p, ok := principalFromContext(r.Context())
	if !ok {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.", "unchanged", false, "authenticate")
		return tunnelapi.RequestContext{}, false
	}
	actor := tunnelapi.Actor{AccountID: p.User.ID, ActorID: p.User.ID, Role: string(p.User.Role)}
	if p.Client != nil {
		actor.MachineID = p.Client.SessionID
		actor.Scopes = append([]string(nil), p.Client.Scopes...)
	}
	return tunnelapi.RequestContext{
		Actor: actor, RequestID: serverdiagnostics.RequestID(r.Context()),
		CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}, true
}

func writeTunnelServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, tunnelstore.ErrNotFound):
		writeTunnelAPIError(w, r, http.StatusNotFound, "operation_not_found", "The operation was not found.", "unchanged", false, "refresh")
	case expectedHTTPErrorOnly(err, tunnelapi.ErrForbidden), expectedHTTPErrorOnly(err, tunnelapi.ErrHostActorRequired):
		writeTunnelAPIError(w, r, http.StatusForbidden, "forbidden", "You are not allowed to access this operation.", "unchanged", false, "authenticate_with_required_scope")
	case expectedHTTPErrorOnly(err, tunnelapi.ErrOperationNotCancellable):
		writeTunnelAPIError(w, r, http.StatusConflict, "operation_not_cancellable", "The operation has started work that cannot be cancelled safely.", "uncertain", false, "wait_for_operation")
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidCursor):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_cursor", "The event cursor is invalid for this resource.", "unchanged", false, "restart_event_stream")
	default:
		writeTunnelAPIError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", "uncertain", true, "retry", err)
	}
}

func writeTunnelEventError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, tunnelapi.ErrForbidden), expectedHTTPErrorOnly(err, tunnelapi.ErrHostActorRequired):
		writeTunnelAPIError(w, r, http.StatusForbidden, "forbidden", "You are not allowed to access these events.", "unchanged", false, "authenticate_with_required_scope")
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidCursor):
		writeTunnelAPIError(w, r, http.StatusBadRequest, "invalid_cursor", "The event cursor is invalid for this resource.", "unchanged", false, "restart_event_stream")
	case expectedHTTPErrorOnly(err, tunnelapi.ErrUnsafeMetadata):
		writeTunnelAPIError(w, r, http.StatusInternalServerError, "unsafe_event_metadata", "An event could not be returned safely.", "unchanged", false, "contact_support", err)
	default:
		writeTunnelAPIError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", "uncertain", true, "retry", err)
	}
}

func writeTunnelAPIError(w http.ResponseWriter, r *http.Request, status int, code, message, outcome string, retryable bool, repairAction string, causes ...error) {
	writeTunnelAPIErrorWithDiagnosticCode(w, r, status, code, code, message, outcome, retryable, repairAction, causes...)
}

func writeTunnelAPIErrorWithDiagnosticCode(w http.ResponseWriter, r *http.Request, status int, code, diagnosticCode, message, outcome string, retryable bool, repairAction string, causes ...error) {
	writeTunnelErrorFull(w, r, status, code, diagnosticCode, message, outcome, retryable, repairAction, nil, causes...)
}

// writeTunnelErrorDetails is writeTunnelAPIError with the error's details (a plan limit's limit and plan).
func writeTunnelErrorDetails(w http.ResponseWriter, r *http.Request, status int, code, message, outcome string, retryable bool, repairAction string, details map[string]any) {
	writeTunnelErrorFull(w, r, status, code, code, message, outcome, retryable, repairAction, details)
}

func writeTunnelErrorFull(w http.ResponseWriter, r *http.Request, status int, code, diagnosticCode, message, outcome string, retryable bool, repairAction string, details map[string]any, causes ...error) {
	httpaccess.NoteCode(r.Context(), code)
	captureSupportFailure(r, status, diagnosticCode, sentry.NewStacktrace(), causes...)
	writeJSON(w, status, ErrorResponse{Error: APIError{
		SupportReference: supportReference(r.Context()),
		Schema:           "paperboat.tunnel/v1", Kind: "error", Code: code, Component: "control",
		Message: message, Outcome: outcome, Retryable: &retryable, RepairAction: repairAction, Details: details,
		RequestID: requestIDFromContext(r.Context()), CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}})
}

// The optional signed selector permits absence for resource-bound runtimes;
// an explicit null is invalid rather than silently becoming unselected.
func validPublisherWorkspaceField(raw []byte, value *string) bool {
	if value != nil {
		return true
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return false
	}
	_, present := document["workspace"]
	return !present
}
