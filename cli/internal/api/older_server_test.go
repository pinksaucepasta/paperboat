package api

import (
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

func TestOlderServerNotice(t *testing.T) {
	const older, newer = "2026.12.23.3", "2026.12.30.1"
	if got, want := OlderServerNotice("pb", newer, older), "pb 2026.12.30.1 is newer than your server (2026.12.23.3). Ask your admin to update it."; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	for _, pair := range [][2]string{{older, newer}, {newer, newer}, {newer, ""}, {"dev-1234", older}, {newer, "development"}} {
		if got := OlderServerNotice("pb", pair[0], pair[1]); got != "" {
			t.Errorf("pb %s, server %s: %q", pair[0], pair[1], got)
		}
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
