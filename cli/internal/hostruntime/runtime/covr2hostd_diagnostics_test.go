//go:build darwin || linux || windows

package runtime

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Diagnostics that cannot be marshalled within the size cap are answered
// 503 with the fixed unavailable body, never a truncated 200: the client
// treats any non-200 as unavailable. The headers keep the failure body out
// of caches and stops it being sniffed as another content type.
func TestCovR2HostdWriteHostDiagnosticsUnavailableWrites503(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeHostDiagnosticsUnavailable(recorder)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q, want application/json", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
	if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want nosniff", got)
	}
	if got := recorder.Body.String(); got != `{"error":"diagnostics_unavailable"}` {
		t.Fatalf("body=%q, want exactly the diagnostics_unavailable error", got)
	}
}
