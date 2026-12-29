package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func TestEdgeListShowsPaperboatRegionsAndPaginates(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") == "" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/selfhost/installations":
			want := url.Values{"scope_kind": {"account"}, "capability": {"tunnel"}, "enrollment_state": {"enrolled"}, "limit": {"200"}, "offset": {"0"}}
			if r.URL.Query().Encode() != want.Encode() {
				t.Errorf("unexpected account installation scope: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(selfhostTestInventoryJSON(`[]`)))
			return
		case "/v1/selfhost/pools/tunnel":
			if r.URL.Query().Encode() != "scope_kind=account" {
				t.Errorf("unexpected account tunnel pool scope: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"data":{"mode":"managed-only","installation_ids":[]}}`))
			return
		case "/v1/edges":
			requests++
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"frankfurt","name":"Frankfurt","status":"ready"}],"next_cursor":"frankfurt","observed_at":"2026-09-23T00:00:00Z"}}`))
		} else if r.URL.Query().Get("cursor") == "frankfurt" {
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"helsinki","name":"Helsinki","status":"draining"}],"observed_at":"2026-09-23T00:00:01Z"}}`))
		} else {
			http.Error(w, "bad cursor", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	var output bytes.Buffer
	if code := run(context.Background(), []string{"--config", configPath, "edge", "list", "--json"}, &output, &output); code != 0 {
		t.Fatalf("code=%d output=%s", code, output.String())
	}
	var document struct {
		Schema  string `json:"schema"`
		Regions []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"regions"`
	}
	if err := json.Unmarshal(output.Bytes(), &document); err != nil || document.Schema != "paperboat.edge-list/v1" || len(document.Regions) != 2 || document.Regions[0].ID != "frankfurt" || document.Regions[0].Name != "Frankfurt" || document.Regions[1].Status != "draining" || requests != 2 {
		t.Fatalf("document=%+v requests=%d error=%v", document, requests, err)
	}
	output.Reset()
	code := run(context.Background(), []string{"--config", configPath, "edge", "list"}, &output, &output)
	// The table pads its columns, so the header is compared by its words.
	if header := strings.Fields(strings.SplitN(output.String(), "\n", 2)[0]); code != 0 || strings.Join(header, " ") != "REGION NAME SOURCE STATUS" || !strings.Contains(output.String(), "Frankfurt") || !strings.Contains(output.String(), "Helsinki") {
		t.Fatalf("human code=%d output=%s", code, output.String())
	}
}

func TestEdgeListRespectsTunnelPoolByActiveWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name, mode, installations, selected, workspace string
		wantHosted                                     bool
		wantSelfhost                                   int
	}{
		{"managed_only", "managed-only", `[]`, `[]`, "", true, 0},
		{"personal_selfhosted_only_allows_more_than_two", "self-hosted-only", `[{"installation_id":"install_1","node_id":"node_1","name":"Edge one","capability":"tunnel","region":"home","scope_kind":"account","scope_id":"account_1","enrollment_state":"enrolled","ready":false},{"installation_id":"install_2","node_id":"node_2","name":"Edge two","capability":"tunnel","region":"home","scope_kind":"account","scope_id":"account_1","enrollment_state":"enrolled","ready":true},{"installation_id":"install_3","node_id":"node_3","name":"Edge three","capability":"tunnel","region":"home","scope_kind":"account","scope_id":"account_1","enrollment_state":"enrolled","ready":true}]`, `["install_1","install_2","install_3"]`, "", false, 3},
		{"team_selfhosted_only", "self-hosted-only", `[{"installation_id":"install_1","node_id":"node_1","name":"Team edge","capability":"tunnel","region":"home","scope_kind":"team","scope_id":"team-one","enrollment_state":"enrolled","ready":true}]`, `["install_1"]`, "team-one", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostedRequests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/selfhost/installations":
					want := url.Values{"scope_kind": {"account"}, "capability": {"tunnel"}, "enrollment_state": {"enrolled"}, "limit": {"200"}, "offset": {"0"}}
					if tc.workspace != "" {
						want.Set("scope_kind", "team")
						want.Set("scope_id", tc.workspace)
					}
					if r.URL.Query().Encode() != want.Encode() {
						t.Errorf("unexpected installation scope: %s, want %s", r.URL.RawQuery, want.Encode())
					}
					_, _ = w.Write([]byte(selfhostTestInventoryJSON(tc.installations)))
				case "/v1/selfhost/pools/tunnel":
					want := "scope_kind=account"
					if tc.workspace != "" {
						want = "scope_id=" + tc.workspace + "&scope_kind=team"
					}
					if r.URL.RawQuery != want {
						t.Errorf("unexpected tunnel pool scope: %s, want %s", r.URL.RawQuery, want)
					}
					_, _ = w.Write([]byte(`{"data":{"mode":"` + tc.mode + `","installation_ids":` + tc.selected + `}}`))
				case "/v1/edges":
					hostedRequests++
					_, _ = w.Write([]byte(`{"data":{"items":[{"id":"fsn1","name":"Falkenstein","status":"ready"}],"observed_at":"2026-09-23T00:00:00Z"}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			root := t.TempDir()
			configPath := filepath.Join(root, "config.json")
			writeTestProfile(t, root, configPath, server.URL)
			var output bytes.Buffer
			args := []string{"--config", configPath}
			if tc.workspace != "" {
				args = append(args, "--workspace", tc.workspace)
			}
			args = append(args, "edge", "list", "--json")
			if code := run(context.Background(), args, &output, &output); code != 0 {
				t.Fatalf("code=%d output=%s", code, output.String())
			}
			var result struct {
				Regions []struct {
					Source string `json:"source"`
					Nodes  []struct {
						Name string `json:"name"`
					} `json:"nodes"`
				} `json:"regions"`
			}
			if err := json.Unmarshal(output.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			hosted, selfhost := false, 0
			for _, region := range result.Regions {
				hosted = hosted || region.Source == "paperboat"
				if region.Source == "self-hosted" {
					selfhost += len(region.Nodes)
				}
			}
			if hosted != tc.wantHosted || selfhost != tc.wantSelfhost || (hostedRequests > 0) != tc.wantHosted {
				t.Fatalf("hosted=%v selfhost=%d hostedRequests=%d", hosted, selfhost, hostedRequests)
			}
		})
	}
}

func TestRelayListResultsUseNativeAuthorityAndSelectedPool(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	inventory := localapi.RelayInventory{Schema: localapi.RelayInventorySchemaV1, Candidates: []localapi.RelayCandidate{
		{NodeID: "hosted_1", Region: "fsn1", State: "ready", ObservedAt: now.Unix() - 2, ExpiresAt: now.Unix() + 30, Roles: []string{"relay"}, Transports: []string{"derp_quic"}},
		{NodeID: "node_1", Region: "hel1", State: "ready", ObservedAt: now.Unix() - 3, ExpiresAt: now.Unix() + 30, Roles: []string{"relay"}, Transports: []string{"derp_quic"}},
		{NodeID: "edge_1", Region: "fsn1", State: "ready", ObservedAt: now.Unix(), ExpiresAt: now.Unix() + 30, Roles: []string{"edge"}, Transports: []string{"http3"}},
	}}
	selected := []api.SelfhostInstallation{{InstallationID: "install_1", NodeID: "node_1", Name: "My relay", Region: "hel1", ScopeKind: "account", ScopeID: "account_1", EnrollmentState: "enrolled", Selected: true}, {InstallationID: "install_2", NodeID: "node_2", Name: "Offline relay", Region: "home", ScopeKind: "team", ScopeID: "team_1", EnrollmentState: "enrolled", Selected: true}}
	names := map[string]string{"fsn1": "Falkenstein"}
	mixed := relayListResults(inventory, selected, names, "mixed", now)
	if len(mixed) != 3 || mixed[0].RelayID != "" || mixed[0].Name != "Falkenstein" || mixed[0].Region != "fsn1" || mixed[0].Status != "reported_ready" || mixed[1].Name != "My relay" || mixed[1].Source != "self-hosted" || mixed[2].RelayID != "node_2" || mixed[2].Region != "home" || mixed[2].Status != "unavailable" {
		t.Fatalf("mixed relays = %+v", mixed)
	}
	strict := relayListResults(inventory, selected, names, "self-hosted-only", now)
	if len(strict) != 2 || strict[0].RelayID != "node_1" || strict[1].RelayID != "node_2" {
		t.Fatalf("strict relays = %+v", strict)
	}
	managedOnly := relayListResults(inventory, selected, names, "managed-only", now)
	if len(managedOnly) != 1 || managedOnly[0].Name != "Falkenstein" || managedOnly[0].Source != "paperboat" {
		t.Fatalf("managed-only relays = %+v", managedOnly)
	}
	stale := relayListResults(inventory, selected, names, "mixed", now.Add(20*time.Second))
	if stale[0].Status != "unavailable" || stale[1].Status != "unavailable" {
		t.Fatalf("stale relays = %+v", stale)
	}
}

// Paperboat's relays are shown per region: two relays of one region are one row, ready while either is,
// and no relay id or node name of a Paperboat relay reaches the output.
func TestRelayListFoldsPaperboatRelaysIntoRegions(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	relay := func(node, region, state string) localapi.RelayCandidate {
		return localapi.RelayCandidate{NodeID: node, Region: region, State: state, ObservedAt: now.Unix() - 1, ExpiresAt: now.Unix() + 30, Roles: []string{"relay"}, Transports: []string{"derp_quic"}}
	}
	inventory := localapi.RelayInventory{Candidates: []localapi.RelayCandidate{relay("relay_a", "frankfurt", "draining"), relay("relay_b", "frankfurt", "ready"), relay("relay_c", "mumbai", "draining")}}
	global := []api.SelfhostInstallation{{NodeID: "relay_a", Name: "Secret node name", Region: "frankfurt", ScopeKind: "global", ScopeID: "global", EnrollmentState: "enrolled"}}
	results := relayListResults(inventory, global, map[string]string{"frankfurt": "Frankfurt"}, "mixed", now)
	if len(results) != 2 || results[0].Region != "frankfurt" || results[0].Name != "Frankfurt" || results[0].Status != "reported_ready" || results[1].Name != "mumbai" || results[1].Status != "unavailable" {
		t.Fatalf("regions = %+v", results)
	}
	encoded, err := json.Marshal(results)
	if err != nil || strings.Contains(string(encoded), "relay_") || strings.Contains(string(encoded), "Secret") {
		t.Fatalf("a Paperboat node leaked into %s (%v)", encoded, err)
	}
}

func TestEdgeRegionsGroupOwnServersUnderTheirRegion(t *testing.T) {
	own := []api.SelfhostInstallation{
		{Name: "rack-1", Region: "home", Ready: false}, {Name: "rack-2", Region: "home", Ready: true}, {Name: "vps", Region: "backup", Ready: false},
	}
	regions := edgeRegions([]api.HostedEdge{{ID: "frankfurt", Name: "Frankfurt", Status: "ready"}}, own)
	if len(regions) != 3 || regions[0].Source != "paperboat" || len(regions[0].Nodes) != 0 ||
		regions[1].ID != "home" || regions[1].Status != "ready" || len(regions[1].Nodes) != 2 || regions[1].Nodes[0].Name != "rack-1" || regions[1].Nodes[0].Status != "unavailable" ||
		regions[2].ID != "backup" || regions[2].Status != "unavailable" {
		t.Fatalf("regions = %+v", regions)
	}
}

func TestSendManagementCommandsAreRegistered(t *testing.T) {
	root := newRootCommand()
	for _, path := range [][]string{{"send", "destination"}, {"send", "destination", "set"}, {"send", "destination", "clear"}, {"send", "list"}, {"send", "status"}, {"send", "cancel"}} {
		command, _, err := root.Find(path)
		if err != nil || command == nil || command.Name() != path[len(path)-1] {
			t.Fatalf("missing %v: %v", path, err)
		}
	}
}

func TestRelayListKeepsUnselectedSignedIdentityWithoutInventingOfflineEntries(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	candidates := localapi.RelayInventory{Candidates: []localapi.RelayCandidate{
		{NodeID: "shared", Region: "hel1", State: "ready", ObservedAt: now.Unix() - 1, ExpiresAt: now.Unix() + 30, Roles: []string{"relay"}, Transports: []string{"derp_quic"}},
		{NodeID: "global", Region: "fsn1", State: "ready", ObservedAt: now.Unix() - 1, ExpiresAt: now.Unix() + 30, Roles: []string{"relay"}, Transports: []string{"derp_quic"}},
	}}
	metadata := []api.SelfhostInstallation{
		{NodeID: "shared", Name: "Shared relay", ScopeKind: "team", ScopeID: "team_1", EnrollmentState: "enrolled"},
		{NodeID: "global", Name: "Paperboat relay", ScopeKind: "global", ScopeID: "global", EnrollmentState: "enrolled"},
		{NodeID: "offline_selected", Name: "Selected offline", ScopeKind: "account", ScopeID: "account_1", EnrollmentState: "enrolled", Selected: true},
		{NodeID: "offline_unselected", Name: "Unselected offline", ScopeKind: "account", ScopeID: "account_1", EnrollmentState: "enrolled"},
	}
	mixed := relayListResults(candidates, metadata, nil, "mixed", now)
	if len(mixed) != 3 || mixed[0].Name != "Shared relay" || mixed[0].Source != "self-hosted" || mixed[0].Status != "reported_ready" || mixed[1].Name != "fsn1" || mixed[1].Source != "paperboat" || mixed[2].RelayID != "offline_selected" || mixed[2].Status != "unavailable" {
		t.Fatalf("mixed relays=%+v", mixed)
	}
	strict := relayListResults(candidates, metadata, nil, "self-hosted-only", now)
	if len(strict) != 1 || strict[0].RelayID != "offline_selected" {
		t.Fatalf("strict relays=%+v", strict)
	}
}

func TestSelfhostInventoryRetainsAuthorizedEnrolledMetadataAndComputesSelection(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprint("invalid_scope_", invalid), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/selfhost/installations" {
					scope := "team"
					if invalid {
						scope = ""
					}
					fmt.Fprint(w, selfhostTestInventoryJSON(fmt.Sprintf(`[{"installation_id":"shared","node_id":"shared_node","name":"Shared relay","capability":"relay","region":"home","scope_kind":%q,"scope_id":"team_1","enrollment_state":"enrolled","ready":true},{"installation_id":"selected","node_id":"selected_node","name":"Offline selected","capability":"relay","region":"home","scope_kind":"account","scope_id":"account_1","enrollment_state":"enrolled","ready":false},{"installation_id":"pending","node_id":"pending_node","name":"Pending relay","capability":"relay","region":"home","scope_kind":"account","scope_id":"account_1","enrollment_state":"pending","ready":false}]`, scope)))
				} else if r.URL.Path == "/v1/selfhost/pools/relay" {
					fmt.Fprint(w, `{"data":{"mode":"mixed","installation_ids":["selected"]}}`)
				} else {
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			items, pool, err := api.New(server.URL, config.Credential{AccessToken: "test-credential"}, server.Client()).SelfhostInventory(context.Background(), "relay")
			if invalid {
				if err == nil {
					t.Fatal("missing authoritative scope accepted")
				}
				return
			}
			if err != nil || pool.Mode != "mixed" || len(items) != 2 || items[0].Name != "Shared relay" || items[0].Selected || !items[1].Selected {
				t.Fatalf("inventory=%+v pool=%+v err=%v", items, pool, err)
			}
		})
	}
}

func selfhostTestInventoryJSON(itemsJSON string) string {
	var items []api.SelfhostInstallation
	if err := json.Unmarshal([]byte(itemsJSON), &items); err != nil {
		panic(err)
	}
	counts := api.SelfhostCounts{}
	for _, item := range items {
		if item.EnrollmentState == "enrolled" {
			counts.Enrolled++
		} else {
			counts.Pending++
		}
		if item.Ready {
			counts.Ready++
		}
	}
	data, err := json.Marshal(map[string]any{"data": api.SelfhostInstallationPage{Installations: items, Pagination: api.Pagination{Limit: 200, Offset: 0, Total: len(items)}, Counts: counts}})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// G-32: an idle machine's signed inventory is minutes old, so the control plane's observation alone made every
// relay "unavailable" although this machine reached both a minute ago. Its own fresh probe counts, and its time is
// the latency shown; a relay whose probe is old and whose observation is old stays unavailable.
func TestRelayListIdleMachineShowsProbedRelaysReady(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	// A relay's lease ends about 30 s after its observation, as in the real signed set.
	relay := func(node, region string, rtt, probedAgo int64) localapi.RelayCandidate {
		c := localapi.RelayCandidate{NodeID: node, Region: region, State: "ready", ObservedAt: now.Unix() - 600, ExpiresAt: now.Unix() - 570, Roles: []string{"relay"}, Transports: []string{"derp_quic"}, RTTMillis: rtt}
		if rtt > 0 {
			c.ProbedAt = now.Unix() - probedAgo
		}
		return c
	}
	inventory := localapi.RelayInventory{Candidates: []localapi.RelayCandidate{relay("relay_eu", "eu", 57, 40), relay("relay_us", "us", 169, 40), relay("relay_ap", "ap", 0, 0), relay("relay_old", "old", 80, 3600)}}
	results := relayListResults(inventory, nil, nil, "mixed", now)
	want := map[string]string{"eu": "reported_ready", "us": "reported_ready", "ap": "unavailable", "old": "unavailable"}
	for _, r := range results {
		if r.Status != want[r.Region] {
			t.Fatalf("%s is %s, want %s (all %+v)", r.Region, r.Status, want[r.Region], results)
		}
	}
	if results[0].UnavailableReason != "" || results[2].UnavailableReason != "no_fresh_probe" || results[3].UnavailableReason != "no_fresh_probe" {
		t.Fatalf("unavailable reasons: %+v", results)
	}
	if results[0].LatencyMillis == nil || *results[0].LatencyMillis != 57 || results[1].LatencyMillis == nil || *results[1].LatencyMillis != 169 {
		t.Fatalf("latency not from this machine's probes: %+v", results)
	}
	setRelayLatency(results, []api.MachineLatency{{Role: "relay", Region: "eu", RTTMillis: 900}})
	if *results[0].LatencyMillis != 57 {
		t.Fatalf("the server's older report replaced this machine's own probe: %d", *results[0].LatencyMillis)
	}
}
