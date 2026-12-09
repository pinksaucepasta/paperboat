package teamidentity

import (
	"context"
	"encoding/json"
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

// A team whose organization exists in WorkOS but whose id was never stored (lost write, restored
// database) got "create organization failed (HTTP 400)" forever (E2E 2026-12-08 G-39: WorkOS answered
// external_id_already_used). Creation adopts the organization whose external_id is exactly the team id.
func TestCreateOrganizationAdoptsExactExternalID(t *testing.T) {
	cases := []struct {
		name       string
		externalID string // default team-a
		createCode string // WorkOS error code of the POST; "" = success
		createHTTP int    // its status (default 400)
		byExternal map[string]any
		lookupCode int
		wantID     string
		wantErr    string
		wantLookup bool
	}{
		{name: "created", wantID: "org_new"},
		{name: "adopts on a 409 too", createCode: "external_id_already_used", createHTTP: http.StatusConflict, byExternal: map[string]any{"id": "org_old", "external_id": "team-a"}, wantID: "org_old", wantLookup: true},
		{name: "adopts exact match", createCode: "external_id_already_used", byExternal: map[string]any{"id": "org_old", "external_id": "team-a"}, wantID: "org_old", wantLookup: true},
		{name: "refuses a different external_id", createCode: "external_id_already_used", byExternal: map[string]any{"id": "org_other", "external_id": "TEAM-A"}, wantErr: "workos create organization failed (HTTP 400 external_id_already_used)", wantLookup: true},
		{name: "refuses an invalid id", createCode: "external_id_already_used", byExternal: map[string]any{"id": "x", "external_id": "team-a"}, wantErr: "HTTP 400 external_id_already_used", wantLookup: true},
		{name: "lookup failure is reported", createCode: "external_id_already_used", lookupCode: http.StatusNotFound, wantErr: "workos read organization by external id failed (HTTP 404 entity_not_found)", wantLookup: true},
		{name: "a dot-segment id is never looked up", externalID: "..", createCode: "external_id_already_used", wantErr: "HTTP 400 external_id_already_used"},
		{name: "other 400 is not adopted", createCode: "invalid_request_parameters", wantErr: "workos create organization failed (HTTP 400 invalid_request_parameters)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			looked := false
			external := tc.externalID
			if external == "" {
				external = "team-a"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/organizations":
					var in map[string]string
					_ = json.NewDecoder(r.Body).Decode(&in)
					if in["external_id"] != external || r.Header.Get("Idempotency-Key") != "key-a" {
						t.Errorf("create body=%v key=%q", in, r.Header.Get("Idempotency-Key"))
					}
					if tc.createCode != "" {
						status := tc.createHTTP
						if status == 0 {
							status = http.StatusBadRequest
						}
						w.WriteHeader(status)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": tc.createCode, "message": "secret-ish provider text"})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "org_new"})
				case r.Method == http.MethodGet && r.URL.Path == "/organizations/external_id/team-a":
					looked = true
					if tc.lookupCode != 0 {
						w.WriteHeader(tc.lookupCode)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": "entity_not_found"})
						return
					}
					_ = json.NewEncoder(w).Encode(tc.byExternal)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			id, err := HTTPWorkOS{BaseURL: srv.URL, APIKey: "sk_test", Client: srv.Client()}.CreateOrganization(context.Background(), "Team A", external, "key-a")
			if looked != tc.wantLookup {
				t.Fatalf("lookup=%v want %v", looked, tc.wantLookup)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || id != "" {
					t.Fatalf("id=%q err=%v, want error containing %q", id, err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "provider text") {
					t.Fatalf("provider message echoed: %v", err)
				}
				return
			}
			if err != nil || id != tc.wantID {
				t.Fatalf("id=%q err=%v, want %q", id, err, tc.wantID)
			}
		})
	}
}

// Only a plain identifier is kept from a WorkOS error body.
func TestErrorCodeKeepsOnlyIdentifiers(t *testing.T) {
	for raw, want := range map[string]string{
		`{"code":"external_id_already_used"}`:        "external_id_already_used",
		`{"code":"Bad Code"}`:                        "",
		`{"code":"a\nb"}`:                            "",
		`{"message":"x"}`:                            "",
		`not json`:                                   "",
		`{"code":"` + strings.Repeat("a", 65) + `"}`: "",
	} {
		if got := errorCode([]byte(raw)); got != want {
			t.Errorf("errorCode(%s)=%q want %q", raw, got, want)
		}
	}
}
