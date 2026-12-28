package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

func TestTemporaryCommandDomainsUsesCanonicalRequestAndSafeProjection(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	var createDomains []string
	var requests []string
	var ownerSessionID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()

		var body struct {
			Lease   api.LeaseOwner `json:"lease"`
			Domains []string       `json:"domains"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode %s %s: %v", r.Method, r.URL.Path, err)
			}
		}

		var value leaseDocument
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels":
			createDomains = append([]string(nil), body.Domains...)
			ownerSessionID = body.Lease.OwnerSessionID
			value = temporaryDomainCommandLease(now, "connecting", ownerSessionID)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/prv_domains":
			value = temporaryDomainCommandLease(now, "ready", ownerSessionID)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/tunnels/prv_domains":
			value = temporaryDomainCommandLease(now, "stopped", ownerSessionID)
			value["allocation_state"], value["edge_state"] = "released", "down"
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"ptv1:tunnel:cHJ2X2RvbWFpbnM:1"`)
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels" {
			w.Header().Set("X-Paperboat-Operation-ID", "operation_tunnel_domains")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
	}))
	defer server.Close()

	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	carrier := &cliTemporaryCarrier{ready: make(chan struct{})}
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := tunnelCobraCommandV1()
	var output lockedTemporaryWriter
	command.SetOut(&output)
	var errorOutput lockedTemporaryWriter
	command.SetErr(&errorOutput)
	command.SetArgs([]string{"3000", "--domain", "BÜCHER.Example.", "--domain", "APP.Example.com.", "--json"})
	result := make(chan error, 1)
	go func() { result <- command.ExecuteContext(context.WithValue(ctx, tunnelDependenciesKey{}, deps)) }()

	select {
	case <-carrier.ready:
	case <-time.After(30 * time.Second):
		select {
		case err := <-result:
			t.Fatalf("carrier did not report readiness; command error: %v", err)
		default:
			t.Fatal("carrier did not report readiness")
		}
	}
	deadline := time.After(30 * time.Second)
	for bytes.Count(output.Bytes(), []byte("\n")) < 3 {
		select {
		case <-deadline:
			t.Fatal("temporary tunnel command did not publish JSON")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	var lease api.TunnelLease
	if err := json.NewDecoder(bytes.NewReader(output.Bytes())).Decode(&lease); err != nil {
		t.Fatalf("JSON output = %q: %v", output.String(), err)
	}
	if lease.ID != "prv_domains" || lease.State != "ready" || lease.Endpoint == "" || len(lease.Domains) != 2 {
		t.Fatalf("lease projection = %#v", lease)
	}
	if got := []string{lease.Domains[0].Hostname, lease.Domains[1].Hostname}; !reflect.DeepEqual(got, []string{"app.example.com", "xn--bcher-kva.example"}) {
		t.Fatalf("domain projection = %#v", got)
	}
	if lease.Domains[0].TunnelID != lease.ID {
		t.Fatalf("domain binding = %#v", lease.Domains[0])
	}
	if bytes.Contains(output.Bytes(), []byte("token")) || bytes.Contains(output.Bytes(), []byte("private_key")) {
		t.Fatalf("JSON output contains a secret-bearing field: %s", output.String())
	}

	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("temporary tunnel command did not stop")
	}
	if errorOutput.Len() != 0 {
		t.Fatalf("JSON emitted prose on stderr: %q", errorOutput.String())
	}
	decoder := json.NewDecoder(bytes.NewReader(output.Bytes()))
	if err := decoder.Decode(&lease); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var event struct {
			OK   bool `json:"ok"`
			Data struct {
				Event    string           `json:"event"`
				TunnelID string           `json:"tunnel_id"`
				Domain   api.TunnelDomain `json:"domain"`
			} `json:"data"`
		}
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if !event.OK || event.Data.Event != "domain_status" || event.Data.TunnelID != lease.ID || event.Data.Domain.State != "ready" {
			t.Fatalf("invalid domain event: %#v", event)
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected trailing output: %v", err)
	}
	mu.Lock()
	gotRequests := append([]string(nil), requests...)
	gotCreateDomains := append([]string(nil), createDomains...)
	mu.Unlock()
	if !reflect.DeepEqual(gotCreateDomains, []string{"app.example.com", "xn--bcher-kva.example"}) {
		t.Fatalf("create domains = %#v", gotCreateDomains)
	}
	if len(gotRequests) < 3 || gotRequests[0] != "POST /v1/tunnels" || gotRequests[1] != "GET /v1/tunnels/prv_domains" {
		t.Fatalf("API request sequence = %#v", gotRequests)
	}
}

func temporaryDomainCommandLease(now time.Time, state, ownerSessionID string) leaseDocument {
	lease := leaseDocument{
		"id": "prv_domains", "account_id": "acct_cli", "actor_id": "actor_cli",
		"owner_machine_id": "machine_cli", "owner_session_id": ownerSessionID, "owner_session_kind": "foreground",
		"target": map[string]string{"scheme": "http", "address": "127.0.0.1:3000"}, "access_mode": "public",
		"endpoint": "https://leased-domain.tunnel.example.test", "endpoint_state": "ready", "lease_deadline": now.Add(time.Hour), "user_deadline": nil,
		"state": state, "allocation_state": "pending", "edge_state": "pending", "origin_state": "unknown",
		"created_at": now, "last_renewed_at": now,
	}
	if state == "ready" {
		lease["allocation_state"], lease["edge_state"], lease["origin_state"] = "ready", "ready", "ready"
	}
	lease["domains"] = []map[string]any{
		{
			"schema": tunnelv1.Schema, "kind": "domain_binding", "id": "domain_app", "account_id": "acct_cli", "tunnel_id": "prv_domains", "route_id": tunnelv1.DefaultRouteID("prv_domains"), "certificate_strategy": "managed", "hostname": "app.example.com", "match_type": "exact", "state": "ready",
			"dns":         map[string]any{"target": "own-0123456789abcdef0123456789abcdef.targets.example.test", "observed_records": []string{"own-0123456789abcdef0123456789abcdef.targets.example.test"}},
			"certificate": map[string]any{"state": "ready", "reference": "certificate_app", "expires_at": now.Add(30 * 24 * time.Hour)}, "generation": 1, "etag": `"domain_app:1"`,
		},
		{
			"schema": tunnelv1.Schema, "kind": "domain_binding", "id": "domain_bucher", "account_id": "acct_cli", "tunnel_id": "prv_domains", "route_id": tunnelv1.DefaultRouteID("prv_domains"), "certificate_strategy": "managed", "hostname": "xn--bcher-kva.example", "match_type": "exact", "state": "ready",
			"dns": map[string]any{"target": "own-0123456789abcdef0123456789abcdef.targets.example.test"}, "certificate": map[string]any{"state": "ready"}, "generation": 1, "etag": `"domain_bucher:1"`,
		},
	}
	return lease
}

func TestObserveTemporaryDomainsDoesNotReportReadyBeforeCertificate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	getCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tunnels/prv_domains" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		mu.Lock()
		getCalls++
		call := getCalls
		mu.Unlock()
		value := temporaryDomainCommandLease(now, "ready", "session_cli")
		if call == 1 {
			value = temporaryDomainCommandLease(now, "connecting", "session_cli")
			domains := value["domains"].([]map[string]any)
			domains[0]["state"] = "waiting_dns"
			domains[0]["certificate"].(map[string]any)["state"] = "issuing"
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"ptv1:tunnel:cHJ2X2RvbWFpbnM:1"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
	}))
	defer server.Close()

	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	writer := &temporaryDomainTestWriter{first: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		observeTemporaryDomainChanges(context.Background(), client, "prv_domains", []string{"app.example.com"}, func(domain api.TunnelDomain) error {
			return writeTemporaryDomainStatus(writer, domain)
		})
		close(done)
	}()
	select {
	case <-writer.first:
	case <-time.After(30 * time.Second):
		t.Fatal("observer did not publish the initial DNS state")
	}
	initial := writer.String()
	if !strings.Contains(initial, "state=waiting_dns") || strings.Contains(initial, "state=ready") {
		t.Fatalf("observer reported an unready domain as ready: %q", initial)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("observer did not stop after readiness")
	}
	final := writer.String()
	if strings.Index(final, "state=waiting_dns") >= strings.Index(final, "state=ready") {
		t.Fatalf("observer status order = %q", final)
	}
}

type temporaryDomainTestWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	once  sync.Once
	first chan struct{}
}

func (w *temporaryDomainTestWriter) Write(value []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(value)
	w.once.Do(func() { close(w.first) })
	return n, err
}

func (w *temporaryDomainTestWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

type temporaryDomainFailWriter struct {
	writes int
	err    error
}

func (w *temporaryDomainFailWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > 1 {
		return 0, w.err
	}
	return len(p), nil
}
func TestTemporaryDomainJSONOutputFailureStopsSession(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	server := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		state, owner := "ready", "session_cli"
		if r.Method == http.MethodPost {
			state = "connecting"
			owner = requestLease(body)["owner_session_id"].(string)
		}
		value := temporaryDomainCommandLease(now, state, owner)
		value["domains"] = value["domains"].([]map[string]any)[:1]
		value["owner_session_kind"] = "local_lease"
		return value, `"ptv1:tunnel:cHJ2X2RvbWFpbnM:1"`, http.StatusOK
	})
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return &productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1)}, nil
	}
	owners := ownedByThisComputer(t, &deps)
	sentinel := errors.New("domain output failed")
	output := &temporaryDomainFailWriter{err: sentinel}
	command := tunnelCobraCommandV1()
	command.SetOut(output)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"3000", "--domain", "app.example.com", "--json"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := command.ExecuteContext(context.WithValue(ctx, tunnelDependenciesKey{}, deps))
	if !errors.Is(err, sentinel) {
		t.Fatalf("output failure was lost: %v", err)
	}
	// Releasing the owner is what ends it: this computer's service then ends the tunnel.
	if owners.count(http.MethodDelete) != 1 {
		t.Fatalf("output failure left temporary tunnel active: %v", owners.methods())
	}
}

// A domain waiting on the user's DNS used to be re-read every 500 ms until it was ready; unchanged
// reads now back off.
func TestObserveTemporaryDomainsBacksOffWhileNothingChanges(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	getCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tunnels/prv_domains" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			return
		}
		mu.Lock()
		getCalls++
		mu.Unlock()
		value := temporaryDomainCommandLease(now, "connecting", "session_cli")
		domains := value["domains"].([]map[string]any)
		domains[0]["state"] = "waiting_dns"
		domains[0]["certificate"].(map[string]any)["state"] = "issuing"
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"ptv1:tunnel:cHJ2X2RvbWFpbnM:1"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 3200*time.Millisecond)
	defer cancel()
	if err := observeTemporaryDomainChanges(ctx, client, "prv_domains", []string{"app.example.com"}, func(api.TunnelDomain) error { return nil }); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	// Reads at 0, 0.5, 1.5 s (then 3.5 s); a fixed 500 ms poll makes 7.
	if getCalls > 4 {
		t.Fatalf("unchanged domain read %d times in 3.2 s, want at most 4", getCalls)
	}
}
