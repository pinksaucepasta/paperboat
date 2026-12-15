package edgehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// Every branded 5xx page reaches the tracker under the reference the visitor saw, once per streak of the path that
// chose it: a 1000-request burst on one name is one event. A 404 is not reported, a failure its writer already
// reported is not reported twice, and another path is its own streak.
func TestErrorPage5xxIsOneTrackerEventPerStreak(t *testing.T) {
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	SetErrorPageReporter(func(ctx context.Context, site string, cause error) {
		if strings.Contains(site, "errorpage_report_test.go") { // other tests' pages are not this test's
			reporter.FailStreak(ctx, site, "error_page", cause)
		}
	})
	defer errorPageReport.Store(nil)

	page := func(status int) string {
		w := httptest.NewRecorder()
		writeErrorPage(w, status, "")
		return w.Header().Get(referenceHeader)
	}
	var first string
	for i := 0; i < 1000; i++ {
		// One call line: the streak key is the call-site chain, this test's line included.
		if ref := page(http.StatusServiceUnavailable); i == 0 {
			first = ref
		}
	}
	got := events()
	if len(got) != 1 {
		t.Fatalf("1000 503 pages on one path: %d events, want 1", len(got))
	}
	if ref := got[0].Tags["support_reference"]; ref != first {
		t.Fatalf("event reference %q, want the first page's %q", ref, first)
	}
	if got[0].Tags["http_status"] != "503" {
		t.Fatalf("event http_status %q, want 503", got[0].Tags["http_status"])
	}

	for i := 0; i < 100; i++ {
		page(http.StatusNotFound)
	}
	request := httptest.NewRequest(http.MethodGet, "https://name.example.test/", nil)
	reported := 0
	answerInternalFailure(httptest.NewRecorder(), request, func(context.Context, error) { reported++ }, "route_match", "", errors.New("ambiguous"))
	if reported != 1 || len(events()) != 1 {
		t.Fatalf("404 pages or an already reported failure sent events: reported %d, events %d", reported, len(events()))
	}

	w := httptest.NewRecorder()
	writeRefusal(w, request, http.StatusServiceUnavailable, "control_unavailable", "title", "message", 0)
	if got := len(events()); got != 2 {
		t.Fatalf("a 503 page from another path: %d events, want 2", got)
	}
}

// Each page path has its own flood bucket: five paths failing in one hour each send their one event, more than one
// shared bucket's burst would let through.
func TestErrorPagePathsDoNotShareAFloodBucket(t *testing.T) {
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	SetErrorPageReporter(func(ctx context.Context, site string, cause error) {
		if strings.Contains(site, "errorpage_report_test.go") {
			reporter.FailStreak(ctx, site, "error_page", cause)
		}
	})
	defer errorPageReport.Store(nil)
	paths := []func(http.ResponseWriter){
		func(w http.ResponseWriter) { writeErrorPage(w, http.StatusServiceUnavailable, "") },
		func(w http.ResponseWriter) { writeErrorPage(w, http.StatusServiceUnavailable, "") },
		func(w http.ResponseWriter) { writeErrorPage(w, http.StatusServiceUnavailable, "") },
		func(w http.ResponseWriter) { writeErrorPage(w, http.StatusServiceUnavailable, "") },
		func(w http.ResponseWriter) { writeErrorPage(w, http.StatusServiceUnavailable, "") },
	}
	for round := 0; round < 10; round++ {
		for _, path := range paths {
			path(httptest.NewRecorder())
		}
	}
	if got := len(events()); got != len(paths) {
		t.Fatalf("%d failing page paths: %d events, want one each", len(paths), got)
	}
}
