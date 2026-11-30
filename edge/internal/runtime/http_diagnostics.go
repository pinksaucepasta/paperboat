package runtime

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

var errHTTPServerDiagnostic = errors.New("HTTP server reported an internal diagnostic")

// net/http supplies already formatted messages containing remote addresses and
// arbitrary panic/error text. Keep a finite signal rather than parsing them.
type httpDiagnosticWriter struct {
	ctx      context.Context
	reporter *reporting.Reporter
}

func (w httpDiagnosticWriter) Write(data []byte) (int, error) {
	if datacarrier.ClientCausedDiagnostic(data) {
		return len(data), nil
	}
	w.reporter.ObserveFailure(w.ctx, "http_server", errHTTPServerDiagnostic)
	return len(data), nil
}
func httpDiagnosticLogger(ctx context.Context, reporter *reporting.Reporter) *log.Logger {
	return log.New(httpDiagnosticWriter{ctx: ctx, reporter: reporter}, "", 0)
}

// httpDiagnosticHandler is the wrapper of the edge's HTTP servers: panic recovery inside the shared end line and 5xx
// report (shared/httpaccess). server is the fixed label of the server in its end lines.
func httpDiagnosticHandler(ctx context.Context, server string, reporter *reporting.Reporter, next http.Handler) http.Handler {
	recovered := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer func() {
			if value := recover(); value != nil {
				// A panic is captured here and an abort is deliberate: neither is the wrapper's to report.
				defer httpaccess.MarkReported(request.Context())
				if value != http.ErrAbortHandler {
					reporter.CaptureFailure(reporting.WithSupportReference(request.Context(), reporting.SupportReference(ctx)), "process_panic", reporting.PanicFailure{})
				}
				// Both net/http and HTTP/3 deliberately suppress ErrAbortHandler logging
				// and abort the stream. No panic payload or partial successful response.
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(writer, request)
	})
	return httpaccess.Wrap(httpaccess.Options{Server: server, HashHost: true, Report: func(ctx context.Context, failure httpaccess.Failure) {
		// An error page is reported by its writer: the edge_http_5xx line and its reference sent to the server.
		if !failure.ErrorPage {
			reporter.HTTPFailure(ctx, failure)
		}
	}}, recovered)
}
