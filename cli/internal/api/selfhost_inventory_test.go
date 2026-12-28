package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestSelfhostInventoryExhaustsPagesWithoutWorkspaceOrDisplayFilters(t *testing.T) {
	const total = 16385
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprint("duplicate_", duplicate), func(t *testing.T) {
			calls, pools := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Has("workspace") || r.URL.Query().Has("capability") {
					t.Errorf("pool policy narrowed by display filters: %s", r.URL.RawQuery)
				}
				if r.URL.Path == "/v1/selfhost/pools/relay" {
					pools++
					fmt.Fprintf(w, `{"data":{"mode":"self-hosted-only","installation_ids":["install_%d"]}}`, total-1)
					return
				}
				if r.URL.Path != "/v1/selfhost/installations" {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
				if r.URL.Query().Get("limit") != "200" || offset != calls*200 {
					t.Errorf("unexpected page %s", r.URL.RawQuery)
				}
				calls++
				end := min(offset+200, total)
				items := []SelfhostInstallation{}
				for i := offset; i < end; i++ {
					id := fmt.Sprintf("install_%d", i)
					if duplicate && i == total-1 {
						id = "install_0"
					}
					items = append(items, SelfhostInstallation{InstallationID: id, NodeID: "shared_physical_node", Name: fmt.Sprintf("Node %d", i), ScopeKind: "account", ScopeID: "account_1", EnrollmentState: "enrolled", Capability: "relay", Region: "selfhost", Ready: true})
				}
				page := SelfhostInstallationPage{Installations: items, Pagination: Pagination{Limit: 200, Offset: offset, Total: total}, Counts: SelfhostCounts{Ready: total, Enrolled: total}}
				if end < total {
					page.Pagination.NextOffset = &end
				}
				json.NewEncoder(w).Encode(map[string]any{"data": page})
			}))
			defer server.Close()
			client := New(server.URL, config.Credential{AccessToken: "test"}, server.Client())
			if err := client.SetWorkspace("team-selected"); err != nil {
				t.Fatal(err)
			}
			items, pool, err := client.SelfhostInventory(context.Background(), "relay")
			if duplicate {
				if !errors.Is(err, ErrSelfhostInventoryInvalid) || items != nil || pools != 0 {
					t.Fatalf("invalid partial inventory used: items=%d pools=%d err=%v", len(items), pools, err)
				}
				return
			}
			if err != nil || len(items) != total || calls != (total+199)/200 || pools != 1 || !items[total-1].Selected || pool.Mode != "self-hosted-only" {
				t.Fatalf("inventory truncated or policy lost: items=%d calls=%d pools=%d err=%v", len(items), calls, pools, err)
			}
		})
	}
}

func TestSelfhostInstallationPagePreservesExplicitScopeQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := url.Values{"scope_kind": {"account"}, "scope_id": {"account_exact"}, "q": {"node name"}, "capability": {"relay"}, "enrollment_state": {"pending"}, "ready": {"false"}, "limit": {"1"}, "offset": {"0"}}
		if r.URL.RawQuery != want.Encode() {
			t.Errorf("explicit scope/query changed: %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"data":{"installations":[],"pagination":{"limit":1,"offset":0,"total":0,"next_offset":null},"counts":{"ready":0,"enrolled":0,"pending":0}}}`)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "test"}, server.Client())
	if err := client.SetWorkspace("team-selected"); err != nil {
		t.Fatal(err)
	}
	_, err := client.SelfhostInstallationsPage(context.Background(), 1, 0, url.Values{"scope_kind": {"account"}, "scope_id": {"account_exact"}, "q": {"node name"}, "capability": {"relay"}, "enrollment_state": {"pending"}, "ready": {"false"}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSelfhostInventoryRejectsIncompleteRequiredPagination(t *testing.T) {
	for _, data := range []string{
		`{"installations":[]}`,
		`{"installations":[],"pagination":{"limit":200,"offset":0,"total":0},"counts":{"ready":0,"enrolled":0,"pending":0}}`,
		`{"installations":[],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null},"counts":{"ready":0,"enrolled":1,"pending":0}}`,
		`{"installations":[],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":0},"counts":{"ready":0,"enrolled":1,"pending":0}}`,
		`{"installations":[],"pagination":{"limit":200,"offset":1,"total":0,"next_offset":null},"counts":{"ready":0,"enrolled":0,"pending":0}}`,
		`{"installations":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null},"counts":{"ready":1,"enrolled":0,"pending":0}}`,
	} {
		t.Run(data, func(t *testing.T) {
			poolRead := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/selfhost/installations" {
					poolRead = true
				}
				fmt.Fprintf(w, `{"data":%s}`, data)
			}))
			defer server.Close()
			items, _, err := New(server.URL, config.Credential{AccessToken: "test"}, server.Client()).SelfhostInventory(context.Background(), "relay")
			if !errors.Is(err, ErrSelfhostInventoryInvalid) || items != nil || poolRead {
				t.Fatalf("incomplete inventory treated as policy: items=%d pool=%v err=%v", len(items), poolRead, err)
			}
		})
	}
}

func TestSelfhostCanceledDiscoveryReturnsNoPartialPool(t *testing.T) {
	for _, phase := range []string{"page", "pool"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls, pools atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/selfhost/installations" {
					pools.Add(1)
					cancel()
					fmt.Fprint(w, `{"data":{"mode":"invalid","installation_ids":[]}}`)
					return
				}
				calls.Add(1)
				if phase == "page" {
					cancel()
					fmt.Fprint(w, `{"data":{"installations":[],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":0},"counts":{"ready":0,"enrolled":1,"pending":0}}}`)
				} else {
					fmt.Fprint(w, `{"data":{"installations":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null},"counts":{"ready":0,"enrolled":0,"pending":0}}}`)
				}
			}))
			defer server.Close()
			items, pool, err := New(server.URL, config.Credential{AccessToken: "test"}, server.Client()).SelfhostInventory(ctx, "relay")
			wantPools := int32(0)
			if phase == "pool" {
				wantPools = 1
			}
			if !errors.Is(err, context.Canceled) || items != nil || calls.Load() != 1 || pools.Load() != wantPools || pool.Mode != "" || len(pool.InstallationIDs) != 0 {
				t.Fatalf("canceled discovery continued: items=%d requests=%d pools=%d err=%v", len(items), calls.Load(), pools.Load(), err)
			}
		})
	}
}

// Every installation names the region its owner enrolled it in (the CLI groups own servers by it).
func TestSelfhostInstallationPageRequiresARegion(t *testing.T) {
	for region, valid := range map[string]bool{"home": true, "": false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":{"installations":[{"installation_id":"i","node_id":"n","name":"rack","capability":"tunnel","region":%q,"scope_kind":"account","scope_id":"a","enrollment_state":"enrolled","ready":true}],"pagination":{"limit":1,"offset":0,"total":1,"next_offset":null},"counts":{"ready":1,"enrolled":1,"pending":0}}}`, region)
		}))
		page, err := New(server.URL, config.Credential{AccessToken: "test"}, server.Client()).SelfhostInstallationsPage(context.Background(), 1, 0, nil)
		server.Close()
		if valid && (err != nil || page.Installations[0].Region != "home") || !valid && err == nil {
			t.Fatalf("region %q: page=%+v err=%v", region, page, err)
		}
	}
}

// Relay pools allow managed-only (empty list) and self-hosted-only with an empty list (the last own relay may be gone).
func TestSelfhostRelayPoolModes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"mixed_empty", `{"data":{"mode":"mixed","installation_ids":[]}}`, true},
		{"self_hosted_only_empty", `{"data":{"mode":"self-hosted-only","installation_ids":[]}}`, true},
		{"managed_only_empty", `{"data":{"mode":"managed-only","installation_ids":[]}}`, true},
		{"managed_only_with_id", `{"data":{"mode":"managed-only","installation_ids":["i1"]}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/selfhost/pools/relay" {
					fmt.Fprint(w, tc.body)
					return
				}
				fmt.Fprint(w, `{"data":{"installations":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null},"counts":{"ready":0,"enrolled":0,"pending":0}}}`)
			}))
			defer server.Close()
			_, pool, err := New(server.URL, config.Credential{AccessToken: "test"}, server.Client()).SelfhostInventory(context.Background(), "relay")
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrSelfhostInventoryInvalid) {
				t.Fatalf("pool=%+v err=%v, valid=%v", pool, err, tc.valid)
			}
		})
	}
}
