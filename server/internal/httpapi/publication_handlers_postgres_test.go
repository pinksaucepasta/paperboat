package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// GET /v1/tunnels is GET /v1/tunnels and GET /v1/tunnels as one list: the same rows for every reader, what runs
// first and newest first, each row once over any page size, and right totals and counts for every filter.
func TestPublicationsMergeTunnelsAndLeasesOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	x := fmt.Sprint(time.Now().UnixNano())
	owner, stranger, many := "pbo"+x, "pbs"+x, "pbm"+x
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) SELECT u,u,u||'@example.test',u,'active' FROM unnest($1::text[]) u`, []string{owner, stranger, many})
	for _, machine := range []struct{ id, user string }{{"mch_a" + x, owner}, {"mch_b" + x, owner}, {"mch_m" + x, many}} {
		exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$1,replace(left($1,5),'_','-'),'linux','amd64','/w','online','occupied',true,ARRAY['tunnel_host'],ARRAY['tunnel_host'])`, machine.id, machine.user)
	}
	// Minute g of the past hour has a temporary and a lasting tunnel made in the same microsecond, so a page can end between them.
	seed := func(account, machine, tag string, count int) {
		exec(`INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,expires_at,summary_code,created_at,updated_at)
 SELECT 'tun_'||$3||g,$1,'app-'||left($3,1)||g,CASE WHEN g%5=0 THEN 'paused' ELSE 'active' END,'private','endpoint_'||gen_random_uuid(),'https://'||$3||'-t'||g||'.tunnel.example.test',$2,$1,
  CASE WHEN g%7=0 THEN now()-interval '1 minute' WHEN g%2=0 THEN now()+interval '1 day' END,'pending',date_trunc('minute',now())-g*interval '1 minute',now() FROM generate_series(1,$4::int) g`, account, machine, tag, count)
		exec(`WITH i AS (SELECT 'prv_'||$3::text||g AS id, $3::text||'-p'||g AS label, g%3=0 AS ended, date_trunc('minute',now())-g*interval '1 minute' AS created FROM generate_series(1,$4::int) g),
 lease AS (INSERT INTO tunnel_leases(tunnel_id,owner_machine_id,owner_session_id,owner_session_kind,lease_deadline,end_reason)
  SELECT id,$2,'session_'||label,'foreground',now()+interval '1 hour',CASE WHEN ended THEN 'stopped' END FROM i),
 made AS (INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at,deleted_at)
  SELECT id,$1,label,CASE WHEN ended THEN 'deleted' ELSE 'active' END,'private','endpoint_'||gen_random_uuid(),'https://'||label||'.tunnel.example.test',$2,$1,created,created,CASE WHEN ended THEN now() END FROM i)
 INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,deleted_at)
  SELECT 'rte_'||id||'_default',id,'default','http','managed',label||'.tunnel.example.test','http','127.0.0.1:3000',CASE WHEN ended THEN 'deleted' ELSE 'active' END,$1,$1,created,created,CASE WHEN ended THEN now() END FROM i`, account, machine, tag, count)
	}
	seed(owner, "mch_a"+x, "a"+x, 15)
	seed(owner, "mch_b"+x, "b"+x, 4)
	seed(many, "mch_m"+x, "m"+x, 1000)
	exec(`INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id,created_at,updated_at)
 SELECT 'rte_'||n||$1,$1,'r'||n,'http','managed','a.example.test',p,100,'http',o,'active',1,$2,$2,now()-n*interval '1 minute',now()
 FROM (VALUES (1,'/api','127.0.0.1:9000'),(2,'/','127.0.0.1:3100')) AS v(n,p,o)`, "tun_a"+x+"1", owner)

	cfg, key := config.Default(), sha256.Sum256([]byte("publications-test"))
	leaseStore, err := tunnelstore.New(store)
	if err != nil {
		t.Fatal(err)
	}
	tunnelRepository, err := tunnelv1.NewRepository(store, "targets.example.test")
	if err != nil {
		t.Fatal(err)
	}
	leaseStore.ConfigureLeaseDomains(tunnelRepository)
	leases, err := tunnellease.NewService(leaseStore, tunnellease.Config{EndpointDomain: "tunnel.example.test", Tunnels: tunnelRepository})
	if err != nil {
		t.Fatal(err)
	}
	builder, err := tunnelv1.NewEndpointBuilder("https://tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	tunnels, err := tunnelv1.NewService(tunnelRepository, tunnelv1.Config{EndpointBuilder: builder, CursorKey: key[:]})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewRouter(Options{Config: cfg, Auth: auth.NewService(store, audit.NewWriter(store), nil, []string{"test-publications-key"}, false), DeviceAuth: &auth.DeviceService{}, Workspaces: workspace.New(store, ""),
		TunnelLeases: leases, Tunnels: tunnels, TunnelAPI: struct{ TunnelAPI }{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	cookies := map[string]string{}
	for _, user := range []string{owner, stranger, many} {
		cookies[user] = "publications-token-" + user
		hash := sha256.Sum256([]byte(cookies[user]))
		exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$1,$2,'test',now()+interval '1 day')`, user, hex.EncodeToString(hash[:]))
	}
	type item struct {
		ID           string
		DesiredState string `json:"desired_state"`
		Lease        *struct{ State string }
		CreatedAt    time.Time  `json:"created_at"`
		ExpiresAt    *time.Time `json:"expires_at"`
		RouteCount   int        `json:"route_count"`
		Target       *struct{ Scheme, Address string }
	}
	type page struct {
		Items      []item
		NextCursor string `json:"next_cursor"`
		Total      int
		Counts     tunnelv1.TunnelCounts
	}
	get := func(user, path string, query url.Values) (int, page) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path+"?"+query.Encode(), nil)
		r.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: cookies[user]})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		for _, cookie := range w.Result().Cookies() {
			if cookie.Name == auth.DevSessionCookieName {
				cookies[user] = cookie.Value
			}
		}
		var out struct{ Data page }
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, out.Data
	}
	all := func(user, path string, limit int, query url.Values) (items []item, first page) {
		t.Helper()
		query = withValue(query, "limit", fmt.Sprint(limit))
		for pages := 0; ; pages++ {
			code, got := get(user, path, query)
			if code != http.StatusOK || pages > 1000 {
				t.Fatalf("GET %s?%s = %d after %d pages", path, query.Encode(), code, pages)
			}
			if pages == 0 {
				first = got
			}
			if got.Total != first.Total || got.Counts != first.Counts {
				t.Fatalf("page %d of %s?%s: total %d counts %+v, the first page said %d %+v", pages+1, path, query.Encode(), got.Total, got.Counts, first.Total, first.Counts)
			}
			items = append(items, got.Items...)
			if got.NextCursor == "" {
				return items, first
			}
			query.Set("cursor", got.NextCursor)
		}
	}
	// What an item is, from its own fields.
	stateOf := func(i item) string {
		switch {
		case i.Lease != nil && slices.Contains([]string{"stopped", "expired", "owner_disconnected"}, i.Lease.State):
			return "ended"
		case i.Lease != nil:
			return "live"
		case i.DesiredState == "paused":
			return "paused"
		case i.ExpiresAt != nil && i.ExpiresAt.Before(time.Now()):
			return "ended"
		}
		return "live"
	}
	for _, user := range []string{owner, stranger} {
		var every []item
		lasting, _ := all(user, "/v1/tunnels", 200, url.Values{"lifetime": {"lasting"}})
		temporary, _ := all(user, "/v1/tunnels", 200, url.Values{"lifetime": {"temporary"}})
		every = append(append(every, lasting...), temporary...)
		ended, _ := all(user, "/v1/tunnels", 200, url.Values{"state": {"ended"}})
		every = append(every, ended...)
		for _, filter := range []url.Values{{}, {"machine_id": {"mch_b" + x}}, {"q": {"-t1"}}, {"q": {"nothing"}}} {
			fits := func(i item) bool {
				return (filter.Get("machine_id") == "" || strings.Contains(i.ID, "_b")) &&
					(filter.Get("q") == "" || filter.Get("q") == "-t1" && i.Lease == nil && strings.HasPrefix(i.ID[len("tun_a"+x):], "1"))
			}
			var counts tunnelv1.TunnelCounts
			for _, i := range every {
				if fits(i) && stateOf(i) == "live" {
					counts.Live++
				} else if fits(i) && stateOf(i) == "paused" {
					counts.Paused++
				}
			}
			for _, state := range []string{"", "live", "paused", "ended"} {
				var want []string
				for _, i := range every {
					if fits(i) && (state == stateOf(i) || state == "" && stateOf(i) != "ended") {
						want = append(want, i.ID)
					}
				}
				for _, limit := range []int{1, 3, 50} {
					query := withValue(filter)
					if state != "" {
						query.Set("state", state)
					}
					items, first := all(user, "/v1/tunnels", limit, query)
					name := fmt.Sprintf("%s: %s by %d", user[:3], query.Encode(), limit)
					var got []string
					for i, row := range items {
						got = append(got, row.ID)
						if i == 0 {
							continue
						}
						before := items[i-1]
						if stateOf(before) != "live" && stateOf(row) == "live" || (stateOf(before) == "live") == (stateOf(row) == "live") && before.CreatedAt.Before(row.CreatedAt) {
							t.Fatalf("%s: %s (%s %s) comes before %s (%s %s)", name, before.ID, stateOf(before), before.CreatedAt, row.ID, stateOf(row), row.CreatedAt)
						}
					}
					slices.Sort(got)
					slices.Sort(want)
					if !slices.Equal(got, want) || first.Total != len(want) || first.Counts != counts {
						t.Fatalf("%s: total %d counts %+v rows %v\nwant %d %+v %v", name, first.Total, first.Counts, got, len(want), counts, want)
					}
				}
			}
		}
		if user == stranger && len(every) != 0 || user == owner && len(every) != 38 {
			t.Fatalf("%s sees %d tunnels", user[:3], len(every))
		}
	}
	// A tunnel leads where its first route does.
	_, first := get(owner, "/v1/tunnels", url.Values{"q": {"tun_a" + x}})
	if got := first.Items[0]; got.ID != "tun_a"+x+"1" || got.Target == nil || got.Target.Address != "127.0.0.1:3100" || got.RouteCount != 2 || first.Items[1].Target != nil {
		t.Fatalf("first tunnels %+v, want the first route's address and two routes", first.Items[:2])
	}
	// A cursor belongs to the filters and the account it was made for.
	_, narrow := get(owner, "/v1/tunnels", url.Values{"limit": {"1"}, "q": {"tun_a" + x}})
	for _, wrong := range []url.Values{{"cursor": {narrow.NextCursor}, "q": {"app"}}, {"cursor": {"bm8"}}, {"state": {"unknown"}}, {"lifetime": {"forever"}}, {"offset": {"1"}}} {
		if code, _ := get(owner, "/v1/tunnels", wrong); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", wrong.Encode(), code)
		}
	}
	// 1,000 lasting and 1,000 temporary tunnels, the most a plan allows: a page with its totals stays well under a second.
	var best time.Duration
	for range 3 {
		started := time.Now()
		if code, got := get(many, "/v1/tunnels", nil); code != http.StatusOK || len(got.Items) != 50 || got.Total != 1000-114+667 { // the 114 active tunnels past their time are with the ended ones
			t.Fatalf("1,000 of each: %d, %d rows of %d", code, len(got.Items), got.Total)
		}
		if run := time.Since(started); best == 0 || run < best {
			best = run
		}
	}
	t.Logf("a page of 1,000 lasting and 1,000 temporary tunnels: %v", best)
	if best > 800*time.Millisecond {
		t.Fatalf("a page took %v, want under 800ms", best)
	}
}

// withValue is a copy of the values with one more.
func withValue(values url.Values, pair ...string) url.Values {
	out := url.Values{}
	for key, value := range values {
		out[key] = slices.Clone(value)
	}
	if len(pair) == 2 {
		out.Set(pair[0], pair[1])
	}
	return out
}
