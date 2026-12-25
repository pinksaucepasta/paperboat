package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
)

// A server with plans has no personal bucket routes, so they answer like any endpoint it lacks.
func TestPersonalBucketRoutesOnlyWithoutPlans(t *testing.T) {
	pass := func(h http.Handler) http.Handler { return h }
	for _, without := range []bool{false, true} {
		service := teambucket.New(nil, "")
		if without {
			service.WithoutPlans(nil)
		}
		mux := http.NewServeMux()
		registerTeamBucketRoutes(mux, service, pass, pass)
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			if _, pattern := mux.Handler(httptest.NewRequest(method, "/v1/me/bucket", nil)); (pattern != "") != without {
				t.Fatalf("without plans %v: %s /v1/me/bucket has pattern %q", without, method, pattern)
			}
		}
	}
}
