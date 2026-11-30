package logging_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/logging"
)

// A 5xx whose handler reports it through Failure is not reported again by the access wrapper; where nothing sends
// events, the wrapper's own report remains.
func TestFailedRequestIsReportedOnce(t *testing.T) {
	for name, disabled := range map[string]bool{"events sent": false, "events off": true} {
		t.Run(name, func(t *testing.T) {
			sink := &fakeSink{}
			sink.disabled.Store(disabled)
			stop := logging.Start(sink)
			defer stop()
			var wrapperReports atomic.Int32
			server := httptest.NewServer(httpaccess.Wrap(httpaccess.Options{Server: "gateway", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Report: func(context.Context, httpaccess.Failure) { wrapperReports.Add(1) }},
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					logging.Failure(r.Context(), 0, errors.New("upstream failed"), "")
					w.WriteHeader(http.StatusBadGateway)
				})))
			response, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			server.Close() // waits for the handler and what follows it
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			logging.Flush(ctx)
			events, reports := len(sink.all()), int(wrapperReports.Load())
			if events+reports != 1 || disabled && reports != 1 {
				t.Fatalf("events %d, wrapper reports %d", events, reports)
			}
		})
	}
}
