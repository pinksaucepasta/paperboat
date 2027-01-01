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
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func TestTunnelLeaseClientFollowsCreateOperationAndUsesETags(t *testing.T) {
	now := time.Now().UTC()
	runtimePrefix := "/v1/runtime/customer.example.test"
	lease := TunnelLease{
		ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		AccessMode: "public", Endpoint: "", EndpointState: "custom_domain_not_ready",
		LeaseDeadline: now.Add(time.Hour), State: "connecting",
		CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzE:1"`,
	}
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer access-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		// A read compares its ETag header with the document, so no proxy may weaken it.
		if got := r.Header.Get("Accept-Encoding"); r.Method == http.MethodGet && got != "identity" {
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
			lease.State, lease.Generation, lease.ETag = "ready", 2, `"ptv1:tunnel:cHJ2XzE:2"`
			lease.LastRenewedAt = time.Now().UTC()
			writeTunnelLeaseEnvelope(t, w, map[string]any{"results": []map[string]any{{"tunnel_id": "prv_1", "status": 200, "etag": `"ptv1:tunnel:cHJ2XzE:2"`, "tunnel": lease}}})
		case r.Method == http.MethodDelete && r.URL.Path == runtimePrefix+"/v1/tunnels/prv_1":
			if r.Header.Get("If-Match") != `"ptv1:tunnel:cHJ2XzE:2"` || r.Header.Get("Idempotency-Key") != "stop-key" || r.Header.Get(tunnelv1.EndLeaseHeader) != "1" {
				t.Errorf("stop headers = %#v", r.Header)
			}
			w.WriteHeader(http.StatusNoContent)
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
	results, err := client.RenewTunnelLeases(context.Background(), []TunnelLeaseRenewal{{TunnelID: created.ID, OwnerSessionID: "session_1"}}, "renew-key")
	if err != nil || results[0].Err != nil {
		t.Fatal(err, results)
	}
	renewed := results[0].Lease
	if renewed.ETag != `"ptv1:tunnel:cHJ2XzE:2"` || renewed.State != "ready" || renewed.Endpoint != "https://tunnel.customer.example.test" || renewed.EndpointState != "ready" {
		t.Fatalf("renewed lease = %#v", renewed)
	}
	if err := client.EndTunnelLease(context.Background(), renewed.ID, renewed.Generation, "stop-key"); err != nil {
		t.Fatal(err)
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
		AccessMode: "public", Endpoint: "http://unsafe.example.test", EndpointState: "ready", LeaseDeadline: time.Now().Add(time.Hour), State: "ready", CreatedAt: time.Now(), LastRenewedAt: time.Now(), Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzE:1"`,
		Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, ActorID: "actor_1",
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

// A tunnel that is already gone is ended; one made lasting since is refused and kept.
func TestEndTunnelLeaseOfAGoneOrLastingTunnel(t *testing.T) {
	for code, status := range map[string]int{"not_found": http.StatusNotFound, "tunnel_permanent": http.StatusConflict} {
		t.Run(code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code}})
			}))
			defer server.Close()
			err := New(server.URL, config.Credential{AccessToken: "access-token"}, server.Client()).EndTunnelLease(context.Background(), "prv_1", 1, "end-key")
			var refusal *APIError
			if status == http.StatusNotFound {
				if err != nil {
					t.Fatalf("a gone tunnel = %v", err)
				}
			} else if !errors.As(err, &refusal) || refusal.Code != code {
				t.Fatalf("a lasting tunnel = %v", err)
			}
		})
	}
}

func TestLeaseResponseValidationDoesNotExposePayload(t *testing.T) {
	now := time.Now().UTC()
	lease := TunnelLease{ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Endpoint: "https://tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), State: "ready", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzE:1"`}
	for _, field := range []string{"etag", "access_mode", "endpoint_state"} {
		t.Run(field, func(t *testing.T) {
			response := lease
			etag := lease.ETag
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
			if !errors.Is(err, ErrUnsafeTunnelResponse) || strings.Contains(err.Error(), "PRIVATE_TOKEN") {
				t.Fatalf("unsafe or untyped validation error: %v", err)
			}
		})
	}
	unavailable := lease
	unavailable.Endpoint = ""
	unavailable.EndpointState = "custom_domain_not_ready"
	unavailable.State = "connecting"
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

// A terminal lease says endpoint_state "ended", with the address it had when it had one.
func TestTunnelLeaseAcceptsEndedOnlyForTerminalLeases(t *testing.T) {
	now := time.Now().UTC()
	lease := TunnelLease{
		ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		AccessMode: "public", EndpointState: "ended",
		LeaseDeadline: now.Add(time.Hour),
		CreatedAt:     now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzE:1"`,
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
	if err := validateTunnelLease(lease); err != nil {
		t.Fatalf("ended lease with its former address refused: %v", err)
	}
	lease.Endpoint = "http://p.example.test"
	if err := validateTunnelLease(lease); !errors.Is(err, ErrTunnelLeaseInvalid) {
		t.Fatalf("ended lease with an unsafe address accepted: %v", err)
	}
}
