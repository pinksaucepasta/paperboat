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
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// GET /v1/search finds each type only for a reader who may open it in the selected workspace.
func TestSearchShowsOnlyWhatTheReaderMayOpen(t *testing.T) {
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
	owner, member, stranger, team := "sro"+x, "srm"+x, "srs"+x, "srt-"+x
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) SELECT u,u,u||'@example.test',u,'active' FROM unnest($1::text[]) u`, []string{owner, member, stranger})
	exec(`INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member)
	exec(`INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+team, team)
	// The team's policy lets the owner alone use terminals and manage previews and tunnels, so the member's lists have none.
	exec(`INSERT INTO workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:test')`, team)
	exec(`INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT p.id,n,false,'account',$2,'all_machines','',a,int4range(1,65536) FROM workspace_policies p CROSS JOIN unnest(ARRAY['terminal','preview_manage','tunnel_manage']) WITH ORDINALITY AS x(a,n) WHERE p.team_id=$1`, team, owner)

	// seed adds one of every type owned by account, in its Personal workspace or in team; every name starts with "nd".
	seed := func(account, team, tag string) map[string]string {
		name, sum := "nd"+tag+x, sha256.Sum256([]byte(tag+x))
		id := map[string]string{"machine": "mch_" + tag + x, "terminal": "trm_" + tag + x, "preview": "prv_" + tag + x, "tunnel": "tun_" + tag + x,
			"domain": "wsd_" + tag + x, "port_name": "pn_" + tag + x, "recipe": "rcp_" + tag + x, "api_token": "apitok_" + tag + x,
			"recording": "rec_" + hex.EncodeToString(sum[:4]) + "-0000-0000-0000-" + hex.EncodeToString(sum[4:10])}
		exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities,owner_team_id)
 VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,ARRAY['terminal_host','preview_launch'],ARRAY['terminal_host','preview_launch'],nullif($4,''))`, id["machine"], account, name, team)
		if team != "" {
			exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, id["machine"], account)
		}
		exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,launch_cwd,runtime_state) VALUES($1,$2,$3,nullif($4,''),$5,'/w','running')`, id["terminal"], id["machine"], account, team, name)
		exec(`INSERT INTO preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline,owner_team_id)
 VALUES($1,$2,$3,$3,$4,'owner_session_'||$1,'foreground','http','127.0.0.1:3000','private',now()+interval '10 minutes',nullif($5,''))`, id["preview"], "https://"+name+".preview.example.test", account, id["machine"], team)
		exec(`INSERT INTO tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,owner_team_id) VALUES($1,$2,$3,'private',$4,$5,$6,$2,nullif($7,''))`,
			id["tunnel"], account, name, testutil.EndpointID(id["tunnel"]), "https://"+testutil.EndpointLabel(testutil.EndpointID(id["tunnel"]))+".tunnel.example.test", id["machine"], team)
		if team != "" { // as creating them in a team does (previewtunnelstore)
			exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'preview',$2,$4),($1,'tunnel',$3,$4)`, team, id["preview"], id["tunnel"], account)
		}
		exec(`INSERT INTO workspace_domains(id,account_id,owner_team_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,nullif($3,''),$4,'x','verified',$2)`, id["domain"], account, team, name+".example.test")
		exec(`INSERT INTO machine_port_names(id,scope,name,port,owner_account_id,owner_team_id,created_by) VALUES($1,'all_machines',$2,3000,CASE WHEN $4='' THEN $3 END,nullif($4,''),$3)`, id["port_name"], name, account, team)
		exec(`INSERT INTO recipes(id,token_id,account_id,team_id,name,source,canonical,auth_hash,expires_at) VALUES($1,$1,$2,nullif($3,''),$4,'','{}'::jsonb,sha256(convert_to($1,'UTF8')),now()+interval '1 hour')`, id["recipe"], account, team, name)
		exec(`INSERT INTO api_tokens(id,account_id,team_id,name,secret_hash,expires_at) VALUES($1,$2,nullif($3,''),$4,sha256(convert_to($1,'UTF8')),now()+interval '1 hour')`, id["api_token"], account, team, name)
		scope := team
		if scope == "" {
			scope = "personal:" + account
		}
		exec(`INSERT INTO session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at) VALUES($1,$2,$3,$4,$5,'rule',1,now())`, id["recording"], scope, id["machine"], name, id["terminal"])
		return id
	}
	phone := "machine_phone" + x
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,$3,'app','android',ARRAY['machines:read'],'active',now(),now())`, "cli_"+x, owner, "nd-phone"+x)
	exec(`INSERT INTO phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,$4,'android',now())`, phone, owner, "cli_"+x, "nd-phone"+x)
	personal, shared := seed(owner, "", "p"), seed(owner, team, "t")

	cfg, writer := config.Default(), audit.NewWriter(store)
	cfg.LocalAccessBaseDomain = "local.example.test"
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	previewStore, err := previewtunnelstore.New(store)
	if err != nil {
		t.Fatal(err)
	}
	cursorKey := sha256.Sum256([]byte("search-test"))
	previews, err := previewv1.NewService(previewStore, previewv1.Config{EndpointDomain: "preview.example.test", CursorKey: cursorKey[:]})
	if err != nil {
		t.Fatal(err)
	}
	tunnelRepository, err := tunnelv1.NewRepository(store)
	if err != nil {
		t.Fatal(err)
	}
	builder, err := tunnelv1.NewEndpointBuilder("https://tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	tunnels, err := tunnelv1.NewService(tunnelRepository, tunnelv1.Config{EndpointBuilder: builder, CursorKey: cursorKey[:]})
	if err != nil {
		t.Fatal(err)
	}
	accounts := auth.NewService(store, writer, nil, []string{"test-search-key"}, false)
	handler := NewRouter(Options{Config: cfg, Auth: accounts, Workspaces: workspace.New(store), Machines: usermachines.New(store, writer, usermachines.Policy{}, nil),
		PreviewLeases: previews, Tunnels: tunnels, Domains: workspacedomain.New(store, workspacedomain.Config{ChallengeZone: "acme.example.test", RoutingBase: "tunnel.example.test"}),
		MachineServices: machineservices.New(store, "local.example.test"), Recordings: recordings.New(store, cfg.Recordings, signer, "https://api.example.test"),
		Recipes: recipes.New(store, writer, nil), APITokens: apitokens.New(store, writer, cfg.APITokens, "test-encryption-key-0123456789abcdef"), Teams: teams.NewService(store),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	cookies := map[string]string{}
	for _, user := range []string{owner, member, stranger} {
		cookies[user] = "search-token-" + user
		hash := sha256.Sum256([]byte(cookies[user]))
		exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$1,$2,'test',now()+interval '1 day')`, user, hex.EncodeToString(hash[:]))
	}
	get := func(user, query string) (int, map[string][]string, []string, string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/v1/search?"+query, nil)
		if user != "" {
			r.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: cookies[user]})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		for _, cookie := range w.Result().Cookies() {
			if cookie.Name == auth.DevSessionCookieName {
				cookies[user] = cookie.Value
			}
		}
		var out struct {
			Data struct {
				Groups []searchGroup
				Failed []string
			}
		}
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		found, more := map[string][]string{}, []string{}
		for _, g := range out.Data.Groups {
			for _, item := range g.Items {
				found[g.Type] = append(found[g.Type], item.ID)
			}
			if g.More {
				more = append(more, g.Type)
			}
		}
		if len(out.Data.Failed) > 0 {
			t.Fatalf("%s %s failed: %v", user, query, out.Data.Failed)
		}
		return w.Code, found, more, w.Body.String()
	}

	types := []string{"machine", "terminal", "preview", "tunnel", "domain", "port_name", "recording", "recipe", "api_token", "member"}
	if _, found, _, _ := get(owner, "workspace=personal&q=ND-PHONE"); len(found) != 1 || !slices.Equal(found["machine"], []string{phone}) {
		t.Errorf("the owner's phone is found as %v, want one of the machines", found)
	}
	if _, found, _, _ := get(member, "workspace="+team+"&q=nd-phone"); len(found) != 0 {
		t.Errorf("a team member finds the owner's phone: %v", found)
	}
	_, mine, _, _ := get(owner, "workspace=personal&q="+strings.ToUpper("nd"))
	_, ours, _, _ := get(owner, "workspace="+team+"&q=nd")
	_, theirs, _, _ := get(stranger, "workspace=personal&q=nd")
	_, others, _, _ := get(member, "workspace="+team+"&q=nd")
	_, people, _, _ := get(member, "workspace="+team+"&q=SRO"+x)
	_, outside, _, _ := get(owner, "workspace=personal&q=sro"+x)
	for _, kind := range types {
		t.Run(kind, func(t *testing.T) {
			if kind == "member" {
				if !slices.Equal(people[kind], []string{owner}) || outside[kind] != nil {
					t.Fatalf("a member finds %v and Personal finds %v", people[kind], outside[kind])
				}
				return
			}
			want := []string{personal[kind]}
			if kind == "machine" {
				want = append(want, phone) // offline, so after the computer
			}
			if !slices.Equal(mine[kind], want) {
				t.Errorf("the owner finds %v in Personal, want %v", mine[kind], want)
			}
			if !slices.Equal(ours[kind], []string{shared[kind]}) {
				t.Errorf("the owner finds %v in the team, want %s", ours[kind], shared[kind])
			}
			if theirs[kind] != nil {
				t.Errorf("another account finds %v", theirs[kind])
			}
			if slices.Contains(others[kind], personal[kind]) {
				t.Errorf("a team member finds the owner's Personal %s", kind)
			}
		})
	}
	// What a plain member's own lists leave out, search leaves out: another person's token, terminal and recipe, and
	// the previews, tunnels and service names the policy keeps from them.
	for _, kind := range []string{"api_token", "terminal", "preview", "tunnel", "recipe", "port_name"} {
		if others[kind] != nil {
			t.Errorf("a member finds another person's %s: %v", kind, others[kind])
		}
	}
	for _, kind := range []string{"domain"} {
		if !slices.Equal(others[kind], []string{shared[kind]}) {
			t.Errorf("a member finds %v, want the team's %s", others[kind], kind)
		}
	}
	if code, _, _, body := get(stranger, "workspace="+team+"&q=nd"); code != http.StatusForbidden {
		t.Fatalf("someone outside the team = %d %s", code, body)
	}
	if code, _, _, _ := get("", "q=nd"); code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d", code)
	}
	for _, query := range []string{"", "q=", "q=%20", "q=nd&limit=0", "q=nd&limit=51", "q=nd&limit=x", "q=nd&type=secret", "q=nd&type=machine,secret", "q=" + strings.Repeat("a", 161)} {
		if code, _, _, _ := get(owner, query); code != http.StatusBadRequest {
			t.Errorf("%q = %d, want 400", query, code)
		}
	}
	if _, found, _, body := get(owner, "workspace=personal&type=machine,port_name,preview"); len(found) != 3 || !strings.Contains(body, `"address":"https://ndp`+x+`.preview.example.test"`) {
		t.Fatalf("types without text = %v %s", found, body)
	}
	// Bounded per type, one type wider.
	for i := range 6 {
		exec(`INSERT INTO api_tokens(id,account_id,name,secret_hash,expires_at) VALUES($1,$2,$3,sha256(convert_to($1,'UTF8')),now()+interval '1 hour')`, fmt.Sprint("apitok_many", i, x), owner, fmt.Sprint("ndmany", i))
	}
	if _, found, more, _ := get(owner, "workspace=personal&q=ndmany"); len(found["api_token"]) != 5 || !slices.Contains(more, "api_token") {
		t.Fatalf("default page = %v, more %v", found, more)
	}
	if _, found, more, _ := get(owner, "workspace=personal&q=ndmany&type=api_token&limit=50"); len(found["api_token"]) != 6 || len(found) != 1 || len(more) != 0 {
		t.Fatalf("wider page = %v, more %v", found, more)
	}
}
