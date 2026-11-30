//go:build darwin || linux || windows

package runtime

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// /healthz names the answering build (service.HealthVersionHeader) so an update can tell its own hostd from the
// previous one still answering during the handover.
func TestLivenessNamesItsBuildVersion(t *testing.T) {
	recorder := httptest.NewRecorder()
	hostLivenessHandler(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if got := recorder.Header().Get("X-Paperboat-Version"); got == "" || got != buildinfo.Version {
		t.Fatalf("version header = %q, want %q", got, buildinfo.Version)
	}
	if recorder.Body.String() != `{"live":true}` {
		t.Fatalf("body = %q", recorder.Body.String())
	}
}
