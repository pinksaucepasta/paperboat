package teamidentity

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
		{name: "refuses a different external_id", createCode: "external_id_already_used", byExternal: map[string]any{"id": "org_other", "external_id": "TEAM-A"}, wantErr: "workos create organization failed (HTTP 400) external_id_already_used", wantLookup: true},
		{name: "refuses an invalid id", createCode: "external_id_already_used", byExternal: map[string]any{"id": "x", "external_id": "team-a"}, wantErr: "HTTP 400) external_id_already_used", wantLookup: true},
		{name: "lookup failure is reported", createCode: "external_id_already_used", lookupCode: http.StatusNotFound, wantErr: "workos read organization by external id failed (HTTP 404)", wantLookup: true},
		{name: "a dot-segment id is never looked up", externalID: "..", createCode: "external_id_already_used", wantErr: "HTTP 400) external_id_already_used"},
		{name: "other 400 is not adopted", createCode: "invalid_request_parameters", wantErr: "workos create organization failed (HTTP 400) invalid_request_parameters"},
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
				return
			}
			if err != nil || id != tc.wantID {
				t.Fatalf("id=%q err=%v, want %q", id, err, tc.wantID)
			}
		})
	}
}

// A provider that never answers is an ErrWorkOS with the transport error as its cause, so callers can tell it from
// our own failures.
func TestWorkOSTransportFailureIsAnErrWorkOS(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	client, url := srv.Client(), srv.URL
	srv.Close()
	_, err := HTTPWorkOS{BaseURL: url, APIKey: "sk_test", Client: client}.CreateOrganization(context.Background(), "Team", "team_1", "key")
	var failure ErrWorkOS
	if !errors.As(err, &failure) || failure.Status != 0 || failure.Rejected() || failure.Cause == nil || !strings.HasPrefix(err.Error(), "workos create organization: ") {
		t.Fatalf("transport failure = %#v (%v)", failure, err)
	}
}
