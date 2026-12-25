package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An agent that runs in a browser asks from its own site, and gets no more than it could without the person's cookies.
func TestAnAgentInABrowserMayAskForTokens(t *testing.T) {
	handler := agentTokenCORS(cors([]string{"https://console.example.test"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })))
	for _, origin := range []string{"https://agent.example.test", "https://console.example.test"} {
		for _, method := range []string{http.MethodOptions, http.MethodPost} {
			r := httptest.NewRequest(method, "/oauth2/token", nil)
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Access-Control-Allow-Credentials") != "" || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Content-Type") {
				t.Errorf("%s from %s: %v", method, origin, w.Header())
			}
		}
	}
	r := httptest.NewRequest(http.MethodOptions, "/v1/auth/password", nil)
	r.Header.Set("Origin", "https://agent.example.test")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("only the addresses for agents are open to every site")
	}
	if !signInRoutes["POST /oauth2/revoke"] {
		t.Error("revoking has no limit")
	}
}
