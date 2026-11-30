package edgehttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type failureRecorder struct {
	mu     sync.Mutex
	events []reporting.LogEvent
}

func (*failureRecorder) LogReporting() bool { return true }
func (r *failureRecorder) CaptureLog(event reporting.LogEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

// reportedBy returns the error events that run sends through a process bridge.
func reportedBy(t *testing.T, run func()) []reporting.LogEvent {
	t.Helper()
	sink := &failureRecorder{}
	stop := logging.Start(sink)
	defer stop()
	run()
	logging.Flush(context.Background())
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return append([]reporting.LogEvent(nil), sink.events...)
}

func TestEdgeRequestFailuresAreOneErrorEventEach(t *testing.T) {
	producer, _, _ := newTestRequestTelemetry(t)
	refused := producer.RoundTripper(telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, syscall.ECONNREFUSED
	}))
	answer := func(status int) http.Handler {
		return producer.Handler(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(status) }))
	}
	serve := func(handler http.Handler, request *http.Request) {
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	request := func() *http.Request {
		return httptest.NewRequest(http.MethodGet, "http://private.example.test/path", nil)
	}

	// A forward that fails is seen by the origin round trip, and again by the request answering 502: one event.
	target, _ := url.Parse("http://origin.invalid")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = refused
	proxy.ErrorHandler = func(writer http.ResponseWriter, _ *http.Request, _ error) { writer.WriteHeader(http.StatusBadGateway) }
	forwarded := reportedBy(t, func() { serve(producer.Handler(proxy), request()) })
	if len(forwarded) != 1 || forwarded[0].Projection.Cause != "connection_refused" || forwarded[0].SupportReference != "" && !reporting.ValidReference(forwarded[0].SupportReference) {
		t.Fatalf("proxied failure: %+v", forwarded)
	}
	alone := reportedBy(t, func() { _, _ = refused.RoundTrip(request()) })
	if len(alone) != 1 {
		t.Fatalf("round trip failure: %+v", alone)
	}

	status := reportedBy(t, func() { serve(answer(http.StatusInternalServerError), request()) })
	if len(status) != 1 || status[0].Projection.HTTPStatus != http.StatusInternalServerError {
		t.Fatalf("5xx answer: %+v", status)
	}
	// The edge's own failures have another source line than 5xx answers, so neither uses up the other's limit.
	broken := reportedBy(t, func() {
		defer func() { _ = recover() }()
		serve(producer.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("x") })), request())
	})
	if len(broken) != 1 || broken[0].SourceLine == status[0].SourceLine {
		t.Fatalf("edge failure: %+v, 5xx at line %d", broken, status[0].SourceLine)
	}

	quiet := reportedBy(t, func() {
		serve(answer(http.StatusOK), request())
		serve(answer(http.StatusNotFound), request())
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		gone := producer.RoundTripper(telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, context.Canceled }))
		_, _ = gone.RoundTrip(request().WithContext(canceled))
		fine := producer.RoundTripper(telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(errReader{io.EOF})}, nil
		}))
		response, err := fine.RoundTrip(request())
		if err != nil {
			t.Fatal(errors.Unwrap(err))
		}
		_, _ = io.ReadAll(response.Body)
		_ = response.Body.Close()
	})
	if len(quiet) != 0 {
		t.Fatalf("success, 4xx and cancellation are not events: %+v", quiet)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
