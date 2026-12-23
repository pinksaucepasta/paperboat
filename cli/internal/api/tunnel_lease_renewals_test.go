package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func renewalTestLease(id string) TunnelLease {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC) // fixed: CreatedAt is part of a lease identity
	return TunnelLease{
		ID: id, AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "local_lease",
		Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public",
		Endpoint: "https://" + id + ".tunnel.example.test", EndpointState: "ready", LeaseDeadline: time.Now().Add(30 * time.Minute).UTC(),
		State: "ready", AllocationState: "ready", EdgeState: "ready", OriginState: "ready", CreatedAt: now, LastRenewedAt: now,
		ETag: renewalTestETag(id, 1),
	}
}

func renewalTestETag(id string, generation int) string {
	return `"ptv1:tunnel:` + base64.RawURLEncoding.EncodeToString([]byte(id)) + `:` + string(rune('0'+generation)) + `"`
}

func TestRenewTunnelLeasesAnswersEachItemAlone(t *testing.T) {
	type wireItem struct {
		TunnelID       string `json:"tunnel_id"`
		OwnerSessionID string `json:"owner_session_id"`
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnel-lease-renewals" || r.Header.Get("Idempotency-Key") != "batch-key" {
			t.Errorf("request = %s %s key %q", r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"))
		}
		proof, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Machine-Proof"))
		if r.Header.Get("X-Paperboat-Machine-Identity") != "machine-token" || !strings.HasPrefix(string(proof), "batch-key|POST|/v1/tunnel-lease-renewals|") {
			t.Errorf("batch is not machine-signed with its own key: identity %q proof %q", r.Header.Get("X-Paperboat-Machine-Identity"), proof)
		}
		var body struct {
			Renewals []wireItem `json:"renewals"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Renewals) != 3 {
			t.Fatalf("body = %+v err %v", body, err)
		}
		results := []map[string]any{}
		for i, item := range body.Renewals {
			if item.OwnerSessionID != "session_1" {
				t.Errorf("item = %+v", item)
			}
			if i == 1 {
				results = append(results, map[string]any{"tunnel_id": item.TunnelID, "status": 412, "error": map[string]any{"code": "generation_conflict", "message": "The tunnel changed; refresh it and retry."}})
				continue
			}
			renewed := renewalTestLease(item.TunnelID)
			results = append(results, map[string]any{"tunnel_id": item.TunnelID, "status": 200, "etag": renewalTestETag(item.TunnelID, 2), "tunnel": renewed})
		}
		writeTunnelLeaseEnvelope(t, w, map[string]any{"results": results})
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "access-token"}, server.Client())
	client.SetMachineAuth(machineAuthTestSource{})
	items := []TunnelLeaseRenewal{}
	for _, id := range []string{"prv_a", "prv_b", "prv_c"} {
		items = append(items, TunnelLeaseRenewal{Lease: renewalTestLease(id), OwnerSessionID: "session_1"})
	}
	results, err := client.RenewTunnelLeases(context.Background(), items, "batch-key")
	if err != nil || len(results) != 3 || requests != 1 {
		t.Fatalf("results %+v err %v requests %d", results, err, requests)
	}
	if results[0].Err != nil || results[0].Lease.ETag != renewalTestETag("prv_a", 2) || results[2].Err != nil || results[2].Lease.ID != "prv_c" {
		t.Fatalf("renewed items = %+v / %+v", results[0], results[2])
	}
	var apiErr *APIError
	if !errors.As(results[1].Err, &apiErr) || apiErr.Status != 412 || apiErr.Code != "generation_conflict" {
		t.Fatalf("stale item error = %v", results[1].Err)
	}
}

func TestRenewTunnelLeasesRefusesAnOversizedBatchBeforeSending(t *testing.T) {
	client := New("http://127.0.0.1:1", config.Credential{AccessToken: "t"}, nil)
	items := make([]TunnelLeaseRenewal, MaxTunnelLeaseRenewals+1)
	if _, err := client.RenewTunnelLeases(context.Background(), items, "batch-key"); !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("err = %v", err)
	}
}

// A temporary tunnel made permanent loses its time limit, and its machine serves it until the edges serve the tunnel: the renewal
// that says so is a success. A limit that goes away otherwise is another lease.
func TestRenewalOfALeaseMadePermanentIsAccepted(t *testing.T) {
	limited := renewalTestLease("prv_a")
	deadline := time.Now().Add(time.Hour).UTC()
	limited.UserDeadline = &deadline
	answer := func(permanent bool) TunnelLeaseRenewalResult {
		renewed := renewalTestLease("prv_a")
		renewed.UserDeadline, renewed.Permanent = nil, permanent
		body, err := json.Marshal(renewed)
		if err != nil {
			t.Fatal(err)
		}
		return renewalResult(limited, http.StatusOK, renewalTestETag("prv_a", 2), body, nil)
	}
	if got := answer(true); got.Err != nil || !got.Lease.Permanent {
		t.Fatalf("renewal of a permanent temporary tunnel = %+v", got)
	}
	if got := answer(false); !errors.Is(got.Err, ErrTunnelLeaseInvalid) {
		t.Fatalf("a time limit gone without a tunnel = %v", got.Err)
	}
}
