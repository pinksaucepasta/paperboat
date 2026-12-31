package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

func TestTheAdminPanelsRoutesAreForItsOwnOrigin(t *testing.T) {
	opts := Options{Config: config.Default(), SignIn: &signin.Service{}}
	opts.Config.HTTP.AdminOrigin, opts.Config.HTTP.BrowserLoginOrigin = "https://admin.example.test", "https://console.example.test"
	opts.Config.HTTP.AllowedOrigins = []string{"https://console.example.test", "https://admin.example.test"}
	for _, c := range []struct {
		method     string
		origins    []string
		own, cloud bool // on a server with its own accounts, and on ours
	}{
		{"POST", []string{"https://admin.example.test"}, true, true},
		{"POST", []string{"https://console.example.test"}, false, false},
		{"POST", []string{"https://admin.example.test", "https://console.example.test"}, false, false},
		{"POST", []string{""}, false, false},
		{"POST", nil, false, true}, // a script on ours; it sends the CSRF token
		{"GET", nil, true, true},
		{"GET", []string{"https://admin.example.test"}, true, true},
		{"GET", []string{"https://console.example.test"}, false, false},
	} {
		r := httptest.NewRequest(c.method, "/v1/operator/login", nil)
		r.Header["Origin"] = c.origins
		cloud := opts
		cloud.SignIn = nil
		if own, ours := operatorOriginAllowed(r, opts), operatorOriginAllowed(r, cloud); own != c.own || ours != c.cloud {
			t.Errorf("%s from %q: own accounts %v, ours %v", c.method, c.origins, own, ours)
		}
	}
	// "Who am I" names the operator, so it answers to nobody else either.
	mux := http.NewServeMux()
	registerOperatorAuthentication(mux, Options{Config: opts.Config, OperatorAuth: &operatorauth.Service{}})
	for origin, want := range map[string]int{"https://admin.example.test": 401, "https://console.example.test": 403} {
		r, w := httptest.NewRequest("GET", "/v1/operator/me", nil), httptest.NewRecorder()
		r.Header.Set("Origin", origin)
		if mux.ServeHTTP(w, r); w.Code != want {
			t.Errorf("/v1/operator/me from %s: %d, want %d", origin, w.Code, want)
		}
	}
}
