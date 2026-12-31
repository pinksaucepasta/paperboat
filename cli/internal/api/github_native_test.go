package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestGitHubNativeLinkRejectsUnsafeBrowserHandoff(t *testing.T) {
	const console = "https://console.example.test"
	for _, test := range []struct{ name, browser string }{
		{"foreign origin", "https://other.invalid/github/connect?link=link#opaque"},
		{"wrong path", console + "/auth/callback?link=link#opaque"},
		{"another request", console + "/github/connect?link=other#opaque"},
		{"no token", console + "/github/connect?link=link"},
		{"valid", console + "/github/connect?link=link#opaque"},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/client-configuration" {
					writeData(w, 200, map[string]any{"version": "1", "machines_url": console + "/machines", "console_url": console})
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/github/native-links" || r.Header.Get("Authorization") != "Bearer native" {
					t.Error("incorrect authenticated start")
					http.Error(w, "bad request", 400)
					return
				}
				writeData(w, 201, GitHubNativeLink{ID: "link", State: "pending", BrowserURL: test.browser, ExpiresAt: time.Now().Add(time.Minute)})
			}))
			defer srv.Close()
			link, err := New(srv.URL, config.Credential{AccessToken: "native"}, nil).StartGitHubNativeLink(context.Background())
			if (err == nil) != (test.name == "valid") {
				t.Fatalf("handoff accepted=%v", err == nil)
			}
			if link.ID != "link" {
				t.Fatal("created operation unavailable for cancellation")
			}
		})
	}
}

func TestGitHubNativeLinkStatusAndCancelPreserveNativeAuthentication(t *testing.T) {
	methods := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/github/native-links/link" || r.Header.Get("Authorization") != "Bearer native" {
			t.Error("incorrect operation authority")
			http.Error(w, "bad request", 400)
			return
		}
		methods = append(methods, r.Method)
		state := "pending"
		if r.Method == http.MethodDelete {
			state = "canceled"
		}
		writeData(w, 200, GitHubNativeLink{ID: "link", State: state})
	}))
	defer srv.Close()
	client := New(srv.URL, config.Credential{AccessToken: "native"}, nil)
	if state, err := client.GitHubNativeLinkStatus(context.Background(), "link"); err != nil || state.State != "pending" {
		t.Fatal("cannot poll own operation")
	}
	if state, err := client.CancelGitHubNativeLink(context.Background(), "link"); err != nil || state.State != "canceled" {
		t.Fatal("cannot cancel own operation")
	}
	if len(methods) != 2 || methods[0] != http.MethodGet || methods[1] != http.MethodDelete {
		t.Fatal("incorrect lifecycle methods")
	}
}
