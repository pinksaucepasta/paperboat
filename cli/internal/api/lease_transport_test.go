package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// The credentials of a request are for this server: a redirect is refused on every API path.
func TestRedirectsAreRefusedForLeaseAndPlainCalls(t *testing.T) {
	followed := 0
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		followed++
		t.Errorf("second host saw headers %#v", r.Header)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "client-token"}, server.Client())
	client.SetMachineAuth(machineAuthTestSource{})
	if err := client.EndTunnelLease(context.Background(), "prv_1", 1, "end-key"); !errors.Is(err, ErrRedirected) {
		t.Fatalf("lease call = %v", err)
	}
	if err := client.doWithHeaders(context.Background(), http.MethodPost, "/v1/tunnels", map[string]string{}, nil, http.Header{"Idempotency-Key": {"create-key"}}); !errors.Is(err, ErrRedirected) {
		t.Fatalf("plain call = %v", err)
	}
	if followed != 0 {
		t.Fatalf("second host received %d requests", followed)
	}
}

func TestTunnelCallsKeepRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":"rate_limited","message":"slow down"}}`))
	}))
	defer server.Close()
	err := New(server.URL, config.Credential{AccessToken: "t"}, server.Client()).EndTunnelLease(context.Background(), "prv_1", 1, "end-key")
	var refusal *APIError
	if !errors.As(err, &refusal) || refusal.RetryAfter != 7*time.Second {
		t.Fatalf("error = %#v", err)
	}
}

// A create whose answer is lost is sent again with the same key, so it makes one tunnel.
func TestCreateTunnelLeaseRetriesALostAnswerWithTheSameKey(t *testing.T) {
	lease := renewalTestLease("prv_a")
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if len(keys) == 1 {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("X-Paperboat-Operation-ID", "op_1")
		writeTunnelLeaseEnvelope(t, w, lease)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "t"}, server.Client())
	created, err := client.CreateTunnelLease(context.Background(), TunnelLeaseCreateRequest{
		Lease: LeaseOwner{OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "local_lease"}, Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:3000"},
	}, "create-key")
	if err != nil || created.ID != "prv_a" || len(keys) != 2 || keys[0] != "create-key" || keys[1] != "create-key" {
		t.Fatalf("keys = %v lease = %q err = %v", keys, created.ID, err)
	}
}
