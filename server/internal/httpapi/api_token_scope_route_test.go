package httpapi

import (
	"net/http/httptest"
	"testing"
)

// A scoped API token reads as its creator, but changes only what its scope is checked on.
func TestScopedTokenRoute(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/v1/favorites", true},
		{"GET", "/v1/machines", true},
		{"GET", "/v1/search", false},
		{"HEAD", "/v1/search", false},
		{"POST", "/v1/machines/m1/exec-descriptor", true},
		{"POST", "/v1/native-private-access/grants", true},
		{"PUT", "/v1/native-private-access/grants", false},
		{"POST", "/v1/native-private-access/other", false},
		{"POST", "/v1/machines/m1/file-transfer-descriptor", true},
		{"POST", "/v1/machines/m1/terminal-sessions", true},
		{"POST", "/v1/terminal-sessions/s1/connection-descriptor", true},
		{"POST", "/v1/machines/m1/events/wait", true},
		{"POST", "/v1/peer-network/config", true},
		{"POST", "/v1/machines/m1/ssh-certificate", true},
		{"POST", "/v1/machines/m1/ssh-descriptor", true},
		{"PUT", "/v1/ssh/client-keys/abc", false},
		{"POST", "/v1/workspaces/acme/policy/explain", true},
		{"POST", "/v1/auth/api-token-sessions", true},
		{"PUT", "/v1/workspaces/acme/policy", false},
		{"PUT", "/v1/favorites", false},
		{"POST", "/v1/teams/acme/machine-grants", false},
		{"PUT", "/v1/machines/m1/capabilities", false},
		{"DELETE", "/v1/machines/m1", false},
		{"POST", "/v1/machines/m1/terminal-sessions/s1/close", true},
		{"POST", "/v1/terminal-sessions/s1/sharing", false},
	} {
		if got := scopedTokenRoute(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
	// pb login registers the session's own endpoint certificate, always as a fresh enrollment
	// (identitybootstrap.EnrollCLI); the server binds it to this session (peeridentity
	// BootstrapFresh: EndpointID is the session), so it reaches nothing beyond the session.
	r := httptest.NewRequest("POST", "/v1/e2ee/bootstrap", nil)
	r.Header.Set("X-Paperboat-Fresh-Enrollment", "1")
	if !scopedTokenRoute(r) {
		t.Error("a scoped session cannot register its own E2EE certificate, so pb login --api-token fails")
	}
	if scopedTokenRoute(httptest.NewRequest("POST", "/v1/workspaces/acme/api-tokens", nil)) {
		t.Error("a scoped token may create API tokens")
	}
	if !scopedTokenRoute(httptest.NewRequest("DELETE", "/v1/workspaces/acme/api-tokens/apitok_1", nil)) {
		t.Error("a scoped token cannot revoke API tokens")
	}
}
