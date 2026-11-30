package httpapi_test

// This file uses only the router's public API and HTTP, so it also compiles against a server without the access
// wrapper, where the unreported 5xx is the failing case.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type storedReports chan supportreport.Record

func (s storedReports) Save(_ context.Context, record supportreport.Record) error {
	s <- record
	return nil
}
func (storedReports) Lookup(context.Context, string, string, string, bool) ([]supportreport.Record, error) {
	return nil, nil
}
func (storedReports) Cleanup(context.Context) error { return nil }

// Every 5xx the API answers is stored as one support report under the reference the response carries: also when the
// code that answered it reported nothing, as http.Error does, and not twice when it did report.
func TestAPIServerStoresOneReportPerServerError(t *testing.T) {
	stored := make(storedReports, 16)
	reports, err := supportreport.New(stored, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer reports.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	reports.SetLogger(quiet)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { reports.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	// The routes edges call are mounted this way.
	edge := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/edge/unreported":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case "/v1/edge/reported":
			supportreport.CaptureFromContext(r.Context(), "paperboat-server", "http_edge", "http_handler", "control_unavailable", errors.New("store unavailable"))
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
	server := httptest.NewServer(httpapi.NewRouter(httpapi.Options{Config: config.Default(), Logger: quiet, SupportReports: reports, EdgeControl: edge}))
	defer server.Close()

	for path, test := range map[string]struct {
		status, reports int
		// stage is what the deploy gate tells the two kinds of report apart by.
		stage string
	}{
		"/v1/edge/unreported": {http.StatusServiceUnavailable, 1, "http_unreported"},
		"/v1/edge/reported":   {http.StatusServiceUnavailable, 1, "http_handler"},
		"/v1/edge/missing":    {http.StatusNotFound, 0, ""},
	} {
		response, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		reference := response.Header.Get("Support-Reference")
		if response.StatusCode != test.status || reference == "" {
			t.Fatalf("%s: status %d reference %q", path, response.StatusCode, reference)
		}
		var got []supportreport.Record
		// Reports are stored in the background; the quiet period is where a second one would show.
		for waiting := true; waiting; {
			limit := time.Second
			if len(got) < test.reports {
				limit = 10 * time.Second
			}
			select {
			case record := <-stored:
				got = append(got, record)
			case <-time.After(limit):
				waiting = false
			}
		}
		if len(got) != test.reports {
			t.Errorf("%s: %d stored reports, want %d: %+v", path, len(got), test.reports, got)
			continue
		}
		for _, record := range got {
			if record.Reference != reference || record.Stage != test.stage {
				t.Errorf("%s: report reference %q stage %q, want %q %q", path, record.Reference, record.Stage, reference, test.stage)
			}
		}
	}
}
