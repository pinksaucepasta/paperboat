package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestTunnelLeaseClientFollowsCreateOperationAndUsesETags(t *testing.T) {
	now := time.Now().UTC()
	runtimePrefix := "/v1/runtime/customer.example.test"
	lease := TunnelLease{
		ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		AccessMode: "public", Endpoint: "", EndpointState: "custom_domain_not_ready",
		LeaseDeadline: now.Add(time.Hour), State: "connecting", AllocationState: "pending", EdgeState: "pending", OriginState: "unknown",
		CreatedAt: now, LastRenewedAt: now,
	}
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer access-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity for strong ETag preservation", got)
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == runtimePrefix+"/v1/tunnels":
			if r.Header.Get("Idempotency-Key") != "create-key" {
				t.Errorf("create idempotency key = %q", r.Header.Get("Idempotency-Key"))
			}
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if _, ok := body["lease"]; !ok {
				t.Error("create of a temporary tunnel sent no lease")
			}
			if domains, ok := body["domains"]; ok {
				t.Errorf("create without domains sent domains = %s", domains)
			}
			w.Header().Set("X-Paperboat-Operation-ID", "op_1")
			writeTunnelLeaseEnvelope(t, w, TunnelOperation{Schema: TunnelV1Schema, Kind: "operation", ID: "op_1", ResourceKind: "tunnel", ResourceID: "prv_1", Phase: "connecting", State: "running", Progress: 50, CorrelationID: "corr_1", CreatedAt: now, UpdatedAt: now})
		case r.Method == http.MethodGet && r.URL.Path == runtimePrefix+"/v1/tunnels/prv_1":
			w.Header().Set("ETag", `"ptv1:tunnel:cHJ2XzE:1"`)
			writeTunnelLeaseEnvelope(t, w, lease)
		case r.Method == http.MethodPost && r.URL.Path == runtimePrefix+"/v1/tunnel-lease-renewals":
			lease.Endpoint, lease.EndpointState = "https://tunnel.customer.example.test", "ready"
			lease.State, lease.AllocationState, lease.EdgeState, lease.OriginState = "ready", "ready", "ready", "ready"
			lease.LastRenewedAt = time.Now().UTC()
			writeTunnelLeaseEnvelope(t, w, map[string]any{"results": []map[string]any{{"tunnel_id": "prv_1", "status": 200, "etag": `"ptv1:tunnel:cHJ2XzE:2"`, "tunnel": lease}}})
		case r.Method == http.MethodDelete && r.URL.Path == runtimePrefix+"/v1/tunnels/prv_1":
			if r.Header.Get("If-Match") != `"ptv1:tunnel:cHJ2XzE:2"` || r.Header.Get("Idempotency-Key") == "" {
				t.Errorf("stop headers = %#v", r.Header)
			}
			lease.Endpoint, lease.EndpointState = "", "custom_domain_not_ready"
			lease.State, lease.AllocationState, lease.EdgeState = "stopped", "released", "down"
			w.Header().Set("ETag", `"ptv1:tunnel:cHJ2XzE:3"`)
			writeTunnelLeaseEnvelope(t, w, lease)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := New(server.URL+runtimePrefix, config.Credential{AccessToken: "access-token"}, server.Client())
	created, err := client.CreateTunnelLease(context.Background(), TunnelLeaseCreateRequest{
		Lease: LeaseOwner{OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground"}, Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:3000"},
	}, "create-key")
	if err != nil {
		t.Fatal(err)
	}
	if created.ETag != `"ptv1:tunnel:cHJ2XzE:1"` || created.ID != "prv_1" || created.CreateOperationID != "op_1" || created.Endpoint != "" || created.EndpointState != "custom_domain_not_ready" {
		t.Fatalf("created lease = %#v", created)
	}
	results, err := client.RenewTunnelLeases(context.Background(), []TunnelLeaseRenewal{{Lease: created, OwnerSessionID: "session_1"}}, "renew-key")
	if err != nil || results[0].Err != nil {
		t.Fatal(err, results)
	}
	renewed := results[0].Lease
	if renewed.ETag != `"ptv1:tunnel:cHJ2XzE:2"` || renewed.State != "ready" || renewed.Endpoint != "https://tunnel.customer.example.test" || renewed.EndpointState != "ready" {
		t.Fatalf("renewed lease = %#v", renewed)
	}
	stopped, err := client.StopTunnelLease(context.Background(), renewed, "stop-key")
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != "stopped" || stopped.Endpoint != "" || stopped.EndpointState != "custom_domain_not_ready" || stopped.ETag != `"ptv1:tunnel:cHJ2XzE:3"` {
		t.Fatalf("stopped lease = %#v", stopped)
	}
	if strings.Join(methods, ",") != "POST "+runtimePrefix+"/v1/tunnels,GET "+runtimePrefix+"/v1/tunnels/prv_1,POST "+runtimePrefix+"/v1/tunnel-lease-renewals,DELETE "+runtimePrefix+"/v1/tunnels/prv_1" {
		t.Fatalf("methods = %v", methods)
	}
}

func TestTunnelLeaseClientRejectsUnsafeResource(t *testing.T) {
	client := New("https://api.example.test", config.Credential{}, nil)
	if _, err := client.CreateTunnelLease(context.Background(), TunnelLeaseCreateRequest{
		Lease: LeaseOwner{OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground"}, Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:3000"}, ExpiresAt: func() *time.Time { value := time.Now().Add(-time.Minute); return &value }(),
	}, "create-key"); !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("past deadline error = %v", err)
	}
	unsafe := TunnelLease{
		ID: "prv_1", AccountID: "acct_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		AccessMode: "public", Endpoint: "http://unsafe.example.test", EndpointState: "ready", LeaseDeadline: time.Now().Add(time.Hour), ETag: `"etag"`,
	}
	if err := validateTunnelLease(unsafe); !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("unsafe endpoint error = %v", err)
	}
}

func writeTunnelLeaseEnvelope(t *testing.T, writer http.ResponseWriter, value any) {
	t.Helper()
	writer.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(writer).Encode(map[string]any{"data": value}); err != nil {
		t.Fatal(err)
	}
}

func TestLeaseStopRefreshesRenewalConflictWithSameKey(t *testing.T) {
	now := time.Now().UTC()
	lease := TunnelLease{ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Endpoint: "https://quiet-river-7.tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), State: "ready", AllocationState: "ready", EdgeState: "ready", OriginState: "ready", CreatedAt: now, LastRenewedAt: now, ETag: `"ptv1:tunnel:cHJ2XzE:1"`}
	deletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
			if r.Header.Get("Idempotency-Key") != "stop-key" {
				t.Error("mutation key changed")
			}
			if deletes == 1 {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"error":{"code":"generation_conflict","message":"renewed"}}`))
				return
			}
			if r.Header.Get("If-Match") != `"ptv1:tunnel:cHJ2XzE:2"` {
				t.Error("stale generation reused")
			}
			lease.State = "stopped"
			lease.AllocationState = "released"
			lease.EdgeState = "down"
		}
		w.Header().Set("ETag", `"ptv1:tunnel:cHJ2XzE:2"`)
		writeTunnelLeaseEnvelope(t, w, lease)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "access-token"}, server.Client())
	stopped, err := client.StopTunnelLease(context.Background(), lease, "stop-key")
	if err != nil || stopped.State != "stopped" || deletes != 2 {
		t.Fatalf("state=%s deletes=%d error=%v", stopped.State, deletes, err)
	}
}

func TestLeaseStopConflictRetriesAreBounded(t *testing.T) {
	now := time.Now().UTC()
	lease := TunnelLease{ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Endpoint: "https://quiet-river-7.tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), State: "ready", AllocationState: "ready", EdgeState: "ready", OriginState: "ready", CreatedAt: now, LastRenewedAt: now, ETag: `"ptv1:tunnel:cHJ2XzE:1"`}
	for _, code := range []string{"generation_conflict", "forbidden"} {
		t.Run(code, func(t *testing.T) {
			deletes, reads := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes++
					w.WriteHeader(409)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code}})
					return
				}
				reads++
				w.Header().Set("ETag", lease.ETag)
				writeTunnelLeaseEnvelope(t, w, lease)
			}))
			defer server.Close()
			client := New(server.URL, config.Credential{AccessToken: "access-token"}, server.Client())
			_, err := client.StopTunnelLease(context.Background(), lease, "same-key")
			want := 1
			if code == "generation_conflict" {
				want = 3
			}
			if err == nil || deletes != want || reads != want-1 {
				t.Fatalf("deletes=%d reads=%d error=%v", deletes, reads, err)
			}
		})
	}
}

func TestLeaseResponseValidationDoesNotExposePayload(t *testing.T) {
	now := time.Now().UTC()
	lease := TunnelLease{ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Endpoint: "https://tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), State: "ready", AllocationState: "ready", EdgeState: "ready", OriginState: "ready", CreatedAt: now, LastRenewedAt: now}
	for _, field := range []string{"etag", "access_mode", "endpoint_state"} {
		t.Run(field, func(t *testing.T) {
			response := lease
			etag := `"ptv1:tunnel:cHJ2XzE:1"`
			if field == "etag" {
				etag = "PRIVATE_TOKEN"
			} else if field == "access_mode" {
				response.AccessMode = "PRIVATE_TOKEN"
			} else {
				response.EndpointState = "unknown"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", etag)
				writeTunnelLeaseEnvelope(t, w, response)
			}))
			defer server.Close()
			_, err := New(server.URL, config.Credential{}, server.Client()).GetTunnelLease(context.Background(), "prv_1")
			if !errors.Is(err, ErrTunnelLeaseInvalid) || strings.Contains(err.Error(), "PRIVATE_TOKEN") {
				t.Fatalf("unsafe or untyped validation error: %v", err)
			}
		})
	}
	unavailable := lease
	unavailable.Endpoint = ""
	unavailable.EndpointState = "custom_domain_not_ready"
	unavailable.State = "connecting"
	unavailable.AllocationState = "pending"
	if err := validateTunnelLease(unavailable); err != nil {
		t.Fatalf("explicitly unavailable custom-domain projection rejected: %v", err)
	}
	for name, invalid := range map[string]TunnelLease{
		"empty endpoint marked ready": func() TunnelLease {
			value := lease
			value.Endpoint = ""
			return value
		}(),
		"endpoint present but custom domain unavailable": func() TunnelLease {
			value := unavailable
			value.Endpoint = "https://tunnel.example.test"
			return value
		}(),
		"ready lease with unavailable custom domain": func() TunnelLease {
			value := unavailable
			value.State = "ready"
			return value
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateTunnelLease(invalid); !errors.Is(err, ErrTunnelLeaseInvalid) {
				t.Fatalf("validation error = %v, want ErrTunnelLeaseInvalid", err)
			}
		})
	}
}

// A terminal lease says endpoint_state "ended" with no endpoint; any other state or an endpoint is refused.
func TestTunnelLeaseAcceptsEndedOnlyForTerminalLeases(t *testing.T) {
	now := time.Now().UTC()
	lease := TunnelLease{
		ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		AccessMode: "public", EndpointState: "ended",
		LeaseDeadline: now.Add(time.Hour), AllocationState: "pending", EdgeState: "pending", OriginState: "unknown",
		CreatedAt: now, LastRenewedAt: now,
	}
	for _, state := range []string{"owner_disconnected", "expired", "stopped"} {
		lease.State = state
		if err := validateTunnelLease(lease); err != nil {
			t.Fatalf("ended %s lease refused: %v", state, err)
		}
	}
	lease.State = "ready"
	if err := validateTunnelLease(lease); !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("ended ready lease accepted: %v", err)
	}
	lease.State, lease.Endpoint = "stopped", "https://p.example.test"
	if err := validateTunnelLease(lease); !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("ended lease with an endpoint accepted: %v", err)
	}
}
