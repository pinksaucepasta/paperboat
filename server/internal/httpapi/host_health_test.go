package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/hosthealth"
)

// A health report is accepted only with its own write-only token, and the body is exact: a case-folded key, a repeated key, an
// extra field or a missing one is refused before any write (a nil store would panic if a report reached Ingest's write).
func TestHostHealthReportNeedsItsTokenAndAnExactBody(t *testing.T) {
	token := strings.Repeat("h", 32)
	mux := http.NewServeMux()
	registerHostHealthRoutes(mux, Options{HostHealth: hosthealth.NewService(nil), HealthReportToken: token})
	post := func(auth, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/v1/operations/host-health/reports", strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	for _, bad := range []string{"", "Bearer ", "Bearer wrong", "Bearer " + token + "x", "Basic " + token} {
		if code := post(bad, `{"source":"hosts","payload":{}}`); code != 401 {
			t.Fatalf("auth %q = %d, want 401", bad, code)
		}
	}
	for _, body := range []string{
		`{"source":"hosts","Source":"deploy","payload":{}}`,
		`{"Source":"hosts","payload":{}}`,
		`{"source":"deploy","source":"hosts","payload":{}}`,
		`{"source":"hosts","payload":{},"extra":1}`,
		`{"source":"hosts"}`,
		`[`,
	} {
		if code := post("Bearer "+token, body); code != 400 {
			t.Fatalf("body %s = %d, want 400", body, code)
		}
	}
	if code := post("Bearer "+token, `{"source":"edge-1","payload":{}}`); code != 400 {
		t.Fatalf("an unknown source = %d, want 400", code)
	}
	none := http.NewServeMux() // no token configured: the route does not exist (and the operator login route is gone)
	registerHostHealthRoutes(none, Options{HostHealth: hosthealth.NewService(nil)})
	r := httptest.NewRequest(http.MethodPost, "/v1/operations/host-health/reports", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	none.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatalf("unconfigured = %d, want 404", w.Code)
	}
}
