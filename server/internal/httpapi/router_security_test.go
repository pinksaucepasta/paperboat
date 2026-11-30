package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The end line never carries a path's ids or codes: it names the registered pattern, also for a request refused
// before the router served it.
func TestLogRouteRedactsMachineUserCodes(t *testing.T) {
	mux := http.NewServeMux()
	nothing := func(http.ResponseWriter, *http.Request) {}
	for _, pattern := range []string{"GET /v1/auth/device/requests/{user_code}", "POST /v1/auth/device/requests/{user_code}/approve", "POST /v1/auth/device/requests/{user_code}/deny", "/"} {
		mux.HandleFunc(pattern, nothing)
	}
	for _, test := range []struct{ method, path, want string }{
		{http.MethodGet, "/v1/auth/device/requests/ABCD-EFGH", "/v1/auth/device/requests/{user_code}"},
		{http.MethodPost, "/v1/auth/device/requests/ABCD-EFGH/approve", "/v1/auth/device/requests/{user_code}/approve"},
		{http.MethodPost, "/v1/auth/device/requests/ABCD-EFGH/deny", "/v1/auth/device/requests/{user_code}/deny"},
		{http.MethodGet, "/v1/secret-token-here", "unmatched"},
	} {
		if got := logRoute(httptest.NewRequest(test.method, test.path, nil), mux); got != test.want {
			t.Errorf("logRoute(%s %s)=%q want=%q", test.method, test.path, got, test.want)
		}
	}
	if got := logRoute(httptest.NewRequest(http.MethodGet, "/v1/auth/device/requests/ABCD-EFGH", nil), nil); got != "unmatched" {
		t.Errorf("without a router: %q", got)
	}
}
