package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/buildinfo"
)

func TestVersionHandlerAnswersOnlyAPlainVersionRequest(t *testing.T) {
	saved := buildinfo.Commit
	buildinfo.Commit = strings.Repeat("a", 40)
	t.Cleanup(func() { buildinfo.Commit = saved })
	handler := versionHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "relay authorization required", http.StatusUnauthorized)
	}))
	for _, tc := range []struct {
		method, path, upgrade string
		code                  int
		body                  string
	}{
		{http.MethodGet, "/version", "", http.StatusOK, `{"commit":"` + strings.Repeat("a", 40) + `"}`},
		{http.MethodHead, "/version", "", http.StatusOK, ""},
		{http.MethodGet, "/version", "websocket", http.StatusUnauthorized, "relay authorization required\n"},
		{http.MethodPost, "/version", "", http.StatusUnauthorized, "relay authorization required\n"},
		{http.MethodGet, "/version/x", "", http.StatusUnauthorized, "relay authorization required\n"},
		{http.MethodGet, "/", "", http.StatusUnauthorized, "relay authorization required\n"},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.upgrade != "" {
			request.Header.Set("Upgrade", tc.upgrade)
		}
		handler.ServeHTTP(response, request)
		if response.Code != tc.code || response.Body.String() != tc.body {
			t.Errorf("%s %s upgrade=%q: got %d %q, want %d %q", tc.method, tc.path, tc.upgrade, response.Code, response.Body.String(), tc.code, tc.body)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/version", nil))
	if response.Header().Get("Content-Type") != "application/json" || response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", response.Header())
	}
}
