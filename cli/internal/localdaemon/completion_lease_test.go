package localdaemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Completion offers the live tunnels of both kinds by name, over every page of the one list.
func TestCompletionOffersLiveTunnelsOfBothKindsByName(t *testing.T) {
	now := time.Now().UTC()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/terminal-sessions" {
			if r.URL.Query().Get("closed") != "false" {
				t.Errorf("completion listed closed terminal sessions: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"sessions": []any{}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 0, "next_offset": nil}}})
			return
		}
		if r.URL.Path != "/v1/tunnels" {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		calls++
		// Without a state the list answers live tunnels only; a lifetime would leave one kind out.
		if query := r.URL.Query(); query.Get("state") != "" || query.Get("lifetime") != "" {
			t.Errorf("completion filtered the tunnel list: %s", r.URL.RawQuery)
		}
		lasting := api.Tunnel{Schema: api.TunnelV1Schema, Kind: "tunnel", ID: "tun_lasting", AccountID: "account_owner", Name: "lasting", AccessMode: "private", DesiredState: "active", Generation: 1, ETag: `"tunnel:tun_lasting:1"`, StableEndpointID: "endpoint_123e4567-e89b-42d3-a456-426614174000", StableEndpoint: "https://lasting.example.test", CreatedByHostID: "machine_owner", CreatedByActorID: "account_owner", SummaryCode: "ready", CreatedAt: now, UpdatedAt: now}
		temporary := api.TunnelLease{ID: "tun_temporary", Name: "quick", AccountID: "account_owner", ActorID: "account_owner", OwnerMachineID: "machine_owner", OwnerSessionID: "session_owner", OwnerSessionKind: "foreground", Target: api.TunnelTarget{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Endpoint: "https://tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), State: "ready", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:` + base64.RawURLEncoding.EncodeToString([]byte("tun_temporary")) + `:1"`}
		page := map[string]any{"items": []any{temporary}, "next_cursor": "page-two"}
		if r.URL.Query().Get("cursor") == "page-two" {
			page = map[string]any{"items": []any{lasting}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": page})
	}))
	defer server.Close()
	source := AuthenticatedMachineSource{ServerURL: server.URL, Auth: &rotatingAuthSource{}, HTTPClient: server.Client()}
	items, err := source.ListCompletionItems(context.Background(), []api.UserMachine{{ID: "machine_owner", EnvironmentID: "environment_owner"}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(items) != 3 || items[1].Kind != "tunnel" || items[1].Value != "lasting" || items[2].Value != "quick" || items[2].Kind != "tunnel" || items[1].EnvironmentID != "environment_owner" || items[2].EnvironmentID != "environment_owner" {
		t.Fatalf("tunnel completion: calls=%d items=%v", calls, items)
	}
}

// Session completions come from one catalog request for the caller's own sessions, never from a request per machine.
func TestCompletionInventoryListsSessionsInOneCatalogRequest(t *testing.T) {
	catalogRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/tunnels":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelPage{}})
		case "/v1/terminal-sessions":
			catalogRequests++
			if query := r.URL.Query(); query.Get("owner") != "mine" {
				t.Errorf("catalog query %q, want owner=mine", r.URL.RawQuery)
			}
			session := func(id, name, machine string) map[string]any {
				return map[string]any{"id": id, "name": name, "state": "running", "target": map[string]any{"kind": "machine", "id": machine, "machine_id": machine}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"sessions": []any{
				session("pts_a", "build", "machine_a"), session("pts_b", "pts_b", "machine_b"), session("pts_x", "other", "machine_unlisted"),
			}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 3, "next_offset": nil}}})
		default:
			t.Errorf("per-machine or unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	source := AuthenticatedMachineSource{ServerURL: server.URL, Auth: &rotatingAuthSource{}, HTTPClient: server.Client()}
	items, err := source.ListCompletionItems(context.Background(), []api.UserMachine{{ID: "machine_a", EnvironmentID: "env_a"}, {ID: "machine_b", EnvironmentID: "env_b"}})
	if err != nil {
		t.Fatal(err)
	}
	var sessions []string
	for _, item := range items {
		if item.Kind == "session" {
			sessions = append(sessions, item.EnvironmentID+"/"+item.Value)
		}
	}
	want := []string{"env_a/build", "env_a/pts_a", "env_b/pts_b"}
	if catalogRequests != 1 || len(sessions) != len(want) || sessions[0] != want[0] || sessions[1] != want[1] || sessions[2] != want[2] {
		t.Fatalf("catalog requests=%d sessions=%v, want 1 and %v", catalogRequests, sessions, want)
	}
}

// Machine names still complete when the temporary tunnel or session lists cannot be read (the server answered
// /v1/tunnels 503 under load and every new daemon completed nothing); the failure is still reported.
func TestCompletionKeepsMachineNamesWhenLeasesAndSessionsFail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"control_unavailable","message":"unavailable"}}`))
	}))
	defer server.Close()
	source := AuthenticatedMachineSource{ServerURL: server.URL, Auth: &rotatingAuthSource{}, HTTPClient: server.Client()}
	items, err := source.ListCompletionItems(context.Background(), []api.UserMachine{{ID: "machine_owner", Alias: "studio", EnvironmentID: "environment_owner", State: "online"}})
	if err == nil {
		t.Fatal("the tunnel and session failures were not reported")
	}
	names := map[string]bool{}
	for _, item := range items {
		if item.Kind == "machine" {
			names[item.Value] = true
		}
	}
	if !names["studio"] || !names["machine_owner"] {
		t.Fatalf("machine names lost: %v", items)
	}
}

// pb send --to completes the tags of the machines that take files, each once.
func TestCompletionHasTheTagsOfMachinesThatTakeFiles(t *testing.T) {
	takes := api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}
	var tags []string
	for _, item := range machineCompletionItems([]api.UserMachine{
		{ID: "m_1", Alias: "one", Tags: []string{"tag:ci", "tag:web"}, Capabilities: takes},
		{ID: "m_2", Alias: "two", Tags: []string{"tag:ci"}, Capabilities: takes},
		{ID: "m_3", Alias: "three", Tags: []string{"tag:view"}},
	}) {
		if item.Kind == "transfer_tag" {
			tags = append(tags, item.Value)
		}
	}
	if strings.Join(tags, " ") != "tag:ci tag:web" {
		t.Fatalf("tags = %q", tags)
	}
}
