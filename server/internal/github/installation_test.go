package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppInstalledMatchesTheAccountsOwnActiveInstallation(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/user/installations") || r.Header.Get("Authorization") != "Bearer token" {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`{"installations":[{"id":1,"account":{"id":11,"login":"an-org"}},{"id":2,"account":{"id":12,"login":"paused"},"suspended_at":"2026-01-01T00:00:00Z"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"installations":[{"id":3,"account":{"id":13,"login":"Second-Page"}}]}`))
	}))
	defer api.Close()
	client := HTTPClient{BaseURL: api.URL, Client: api.Client()}
	for account, want := range map[int64]string{11: "an-org true", 13: "Second-Page true", 12: "paused false", 14: " false"} {
		installed, login, err := client.AppInstalled(context.Background(), "token", account)
		if got := fmt.Sprint(login, " ", installed); err != nil || got != want {
			t.Fatalf("%d: %q, %v; want %q", account, got, err, want)
		}
	}
}
