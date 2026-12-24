package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

func TestTheAdminPanelsRoutesAreForItsOwnOrigin(t *testing.T) {
	opts := Options{Config: config.Default(), SignIn: &signin.Service{ConsoleOrigin: "https://console.example.test", AdminOrigin: "https://admin.example.test"}}
	opts.Config.HTTP.AllowedOrigins = []string{"https://console.example.test", "https://admin.example.test"}
	for _, c := range []struct {
		method  string
		origins []string
		want    bool
	}{
		{"POST", []string{"https://admin.example.test"}, true},
		{"POST", []string{"https://console.example.test"}, false},
		{"POST", []string{"https://admin.example.test", "https://console.example.test"}, false},
		{"POST", nil, false},
		{"GET", nil, true},
		{"GET", []string{"https://console.example.test"}, false},
	} {
		r := httptest.NewRequest(c.method, "/v1/operator/login", nil)
		r.Header["Origin"] = c.origins
		if got := operatorOriginAllowed(r, opts); got != c.want {
			t.Errorf("%s from %v: %v", c.method, c.origins, got)
		}
	}
	opts.SignIn = nil
	r := httptest.NewRequest("POST", "/v1/operator/login", nil)
	r.Header.Set("Origin", "https://console.example.test")
	if !operatorOriginAllowed(r, opts) {
		t.Error("the hosted service's own rule changed")
	}
}
