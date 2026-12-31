package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

func TestOlderServerNotice(t *testing.T) {
	const older, newer = "2026.12.23.3", "2026.12.30.1"
	own := `,"installer_server_url":"https://api.example.test"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines"`+own+`}}`)
	}))
	defer server.Close()
	notice := func(running, named string) string {
		return OlderServerNotice(t.Context(), server.URL, server.Client(), "pb", running, named)
	}
	if got, want := notice(newer, older), "pb 2026.12.30.1 is newer than your server (2026.12.23.3). Ask your admin to update it."; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	for _, pair := range [][2]string{{older, newer}, {newer, newer}, {newer, ""}, {"dev-1234", older}, {newer, "development"}} {
		if got := notice(pair[0], pair[1]); got != "" {
			t.Errorf("pb %s, server %s: %q", pair[0], pair[1], got)
		}
	}
	own = "" // Paperboat's own server while a release goes out
	if got := notice(newer, older); got != "" {
		t.Errorf("Paperboat's own server: %q", got)
	}
}

func TestWhichFailuresAnOlderServerMayCause(t *testing.T) {
	refused := func(status int, code string) error { return &APIError{Status: status, Code: code} }
	for name, err := range map[string]error{
		"no endpoint":          refused(404, serverfeature.MissingCode),
		"an unknown field":     refused(400, "validation_failed"),
		"an unknown scope":     refused(400, "invalid_scope"),
		"a wrong method":       refused(405, ""),
		"a failure inside":     refused(500, "internal_error"),
		"an unreadable answer": fmt.Errorf("list: %w", &ResponseDecodeError{Err: errors.New("x")}),
		"an unsafe answer":     ErrUnsafeTunnelResponse,
	} {
		if !OlderServerMayCause(err) {
			t.Errorf("%s: not said", name)
		}
	}
	for name, err := range map[string]error{
		"a revoked sign-in":  refused(400, "invalid_grant"),
		"a refused name":     refused(400, "invalid_machine_name"),
		"a reserved name":    refused(400, "subdomain_reserved"),
		"a missing domain":   refused(400, "tunnel_domain_required"),
		"signed out":         refused(401, "unauthenticated"),
		"refused by a rule":  refused(403, "outside_token_scope"),
		"a wrong name":       refused(404, "tunnel_not_found"),
		"taken":              refused(409, "tunnel_name_conflict"),
		"a known 400":        refused(400, "invalid_policy"),
		"too many requests":  refused(429, "rate_limited"),
		"away":               refused(503, "service_unavailable"),
		"no network":         errors.New("dial tcp: connection refused"),
		"this pb is too old": refused(426, "update_required"),
		"waits for approval": refused(403, WaitingForApprovalCode),
	} {
		if OlderServerMayCause(err) {
			t.Errorf("%s: blamed on the server's version", name)
		}
	}
}
