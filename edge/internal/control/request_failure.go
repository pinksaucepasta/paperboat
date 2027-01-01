package control

import (
	"context"
	"io"
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// RequestFailure carries a compile-time control path, status and fixed category. For an HTTP answer it also
// keeps who answered (the server's Request-Id, else a proxy's Via/Server header) and a short excerpt of the body,
// both passed through the redactor of every report (shared/redact), so a refusal names its responder.
type RequestFailure struct {
	Path             string
	Status           int
	Category         string
	SupportReference string
	Responder        string
	Body             string
	Err              error
	Cause            error
	// Answered: the server itself answered, not a proxy in front of it (supportref.Answered).
	Answered bool
}

const responseExcerptBytes = 200

// responseFailure reads a non-2xx answer (bounded) and keeps its responder and body excerpt.
func responseFailure(ctx context.Context, path string, response *http.Response, maximum int64) *RequestFailure {
	head := make([]byte, 16<<10) // a maintenance refusal is read whole; only an excerpt is kept
	n, _ := io.ReadFull(response.Body, head)
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maximum))
	return answeredFailure(ctx, path, response, head[:n])
}

// answeredFailure is responseFailure for an answer whose body the caller already read (an excerpt of it is kept).
func answeredFailure(ctx context.Context, path string, response *http.Response, body []byte) *RequestFailure {
	// Any request may be the first to hear of maintenance, before a heartbeat told this node; none of them failed.
	var cause error
	if _, on := maintenance.FromResponse(response.StatusCode, body); on {
		cause = ErrMaintenance
	}
	body = body[:min(len(body), responseExcerptBytes)]
	responder := ""
	if id := response.Header.Get("Request-Id"); id != "" {
		responder = "server request " + id
	} else if via := response.Header.Get("Via"); via != "" {
		responder = "via " + via
	} else if server := response.Header.Get("Server"); server != "" {
		responder = "server header " + server
	}
	// The server answers under the reference it was sent (it adopts it) or, when that was refused, the one it minted:
	// the answer's is the one it stored.
	reference := controlReference(ctx)
	if answered := response.Header.Get(supportref.Header); supportref.Valid(answered) {
		reference = answered
	}
	return &RequestFailure{Path: path, Status: response.StatusCode, Category: "http_status", SupportReference: reference,
		Responder: redact.ErrorText(responder), Body: redact.ResponseText(string(body)), Err: ErrControlUnavailable, Cause: cause, Answered: supportref.Answered(response.Header)}
}

func (e *RequestFailure) Error() string   { return "control request failed" }
func (e *RequestFailure) Unwrap() []error { return []error{e.Err, e.Cause} }
func (e *RequestFailure) DiagnosticPath() string {
	if e == nil {
		return ""
	}
	return e.Path
}
func (e *RequestFailure) DiagnosticResponse() (responder, body string) {
	if e == nil {
		return "", ""
	}
	return e.Responder, e.Body
}
func (e *RequestFailure) DiagnosticAnswered() bool { return e != nil && e.Answered }
func (e *RequestFailure) DiagnosticStatus() int {
	if e == nil {
		return 0
	}
	return e.Status
}

// documentFailure retains a decoder/parser cause without retaining private
// input in the public message. Unlike RequestFailure, its semantic validation
// has not already been published by the HTTP attempt owner.
type documentFailure struct {
	sentinel error
	cause    error
}

func (e documentFailure) Error() string   { return "control document is invalid" }
func (e documentFailure) Unwrap() []error { return []error{e.sentinel, e.cause} }
