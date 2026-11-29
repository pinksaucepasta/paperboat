package edgehttp

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Names are visitors' choice, so the reason lines are bounded per second and never carry the name itself.
func TestUnservedLinesAreBoundedAndHideTheName(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(previous)
	for range 10 * unservedPerSecond {
		logUnserved("tls_not_found", "secret-name.preview.test")
	}
	lines := strings.Count(out.String(), "preview_unserved")
	if lines == 0 || lines > 2*unservedPerSecond || strings.Contains(out.String(), "secret-name") {
		t.Fatalf("%d lines: %.200s", lines, out.String())
	}
}

// A not-found page logs its own reference and which check answered it.
func TestNotFoundPageLogsItsReferenceAndCallSite(t *testing.T) {
	time.Sleep(time.Until(time.Unix(time.Now().Unix()+1, 0))) // a fresh per-second budget
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(previous)
	w := httptest.NewRecorder()
	writeErrorPage(w, 404, "")
	ref := w.Header().Get(referenceHeader)
	if logged := out.String(); ref == "" || !strings.Contains(logged, ref) || !strings.Contains(logged, "unserved_log_test.go:") {
		t.Fatalf("reference %q not logged with its call site: %s", ref, logged)
	}
}

// A line about no particular name (the error page) carries no digest of an empty name.
func TestUnservedLineWithoutANameHasNoDigest(t *testing.T) {
	time.Sleep(time.Until(time.Unix(time.Now().Unix()+1, 0)))
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(previous)
	logUnserved("page_404", "", "reference", "support_x")
	if strings.Contains(out.String(), "name=") || !strings.Contains(out.String(), "page_404") {
		t.Fatalf("line %q", out.String())
	}
}
