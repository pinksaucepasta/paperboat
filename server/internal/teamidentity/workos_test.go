package teamidentity

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// WorkOS does not fill a directory user's groups (live, 2026-10-23: both test users had
// "groups": [] while GET /directory_users?group= listed them), so group membership, and with it
// the group → role mapping, comes from listing each group's users.
func TestOrganizationReadsGroupMembershipPerGroup(t *testing.T) {
	user := func(id, email string) map[string]any {
		return map[string]any{"id": id, "email": email, "state": "active", "groups": []any{}}
	}
	pages := map[string]any{
		"/organizations/org_1": map[string]any{"id": "org_1", "domains": []any{}},
		"/connections":         map[string]any{"data": []any{}},
		"/directories":         map[string]any{"data": []any{map[string]any{"id": "dir_1", "type": "generic scim v2.0", "state": "linked"}}},
		"/directory_groups":    map[string]any{"data": []any{map[string]any{"id": "g_eng", "name": "eng"}, map[string]any{"id": "g_fin", "name": "finance"}}},
	}
	users := map[string][]any{
		"dir_1": {user("du_alice", "Alice@Example.test"), user("du_bob", "bob@example.test")},
		"g_eng": {user("du_alice", "alice@example.test")},
		"g_fin": {user("du_bob", "bob@example.test"), user("du_alice", "alice@example.test")},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/directory_users" {
			key := r.URL.Query().Get("directory") + r.URL.Query().Get("group")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": users[key], "list_metadata": map[string]any{}})
			return
		}
		page, ok := pages[r.URL.Path]
		if !ok {
			t.Errorf("unexpected %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	state, err := HTTPWorkOS{BaseURL: srv.URL, APIKey: "sk_test", Client: srv.Client()}.Organization(context.Background(), "org_1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, u := range state.Users {
		got[u.Email] = u.Groups
	}
	if len(state.Users) != 2 || !slices.Equal(got["alice@example.test"], []string{"g_eng", "g_fin"}) || !slices.Equal(got["bob@example.test"], []string{"g_fin"}) {
		t.Fatalf("users = %+v", state.Users)
	}
}

// P-27: a WorkOS refusal (400) keeps the provider's code and a bounded, printable message and counts as rejected;
// a 5xx, 401 or 429 stays provider unavailability and keeps nothing of the body.
func TestWorkOSRefusalKeepsAPrintableReason(t *testing.T) {
	answer := func(status int, body string) error {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		defer srv.Close()
		_, err := HTTPWorkOS{BaseURL: srv.URL, APIKey: "sk_test", Client: srv.Client()}.CreateOrganization(context.Background(), "Team", "team_1", "key")
		return err
	}
	var refusal ErrWorkOS
	err := answer(http.StatusBadRequest, `{"code":"invalid_request_parameters","message":"Domain example.test is already\u001b[31m used by\u202e another organization.\n","secret":"sk_live_x"}`)
	if !errors.As(err, &refusal) || !refusal.Rejected() || refusal.Code != "invalid_request_parameters" ||
		refusal.Reason != "Domain example.test is already[31m used by another organization." || strings.Contains(err.Error(), "sk_live_x") {
		t.Fatalf("refusal = %#v (%v)", refusal, err)
	}
	err = answer(http.StatusUnprocessableEntity, `{"errors":[{"code":"domain_invalid","message":"`+strings.Repeat("x", 300)+`"}]}`)
	if !errors.As(err, &refusal) || refusal.Code != "domain_invalid" || len([]rune(refusal.Reason)) != maxRefusalReason+1 || !strings.HasSuffix(refusal.Reason, "…") {
		t.Fatalf("long refusal = %#v", refusal)
	}
	err = answer(http.StatusBadRequest, `{"code":"bad code with spaces","message":""}`)
	if !errors.As(err, &refusal) || refusal.Code != "" || refusal.Reason != "" || !refusal.Rejected() {
		t.Fatalf("malformed refusal = %#v", refusal)
	}
	for _, status := range []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusNotFound, http.StatusTooManyRequests} {
		err = answer(status, `{"code":"x","message":"should not be kept"}`)
		if !errors.As(err, &refusal) || refusal.Rejected() || refusal.Code != "" || refusal.Reason != "" {
			t.Fatalf("HTTP %d = %#v", status, refusal)
		}
	}
}
