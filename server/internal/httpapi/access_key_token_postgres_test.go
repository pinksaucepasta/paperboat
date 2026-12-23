package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The access keys of a tunnel or preview outside an API token's workspace or scope answer it, and a pb session made from
// it, like ones that do not exist, although its creator manages them all.
func TestAnAPITokenReachesNoAccessKeyOutsideItPostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t, func(store *db.DB, opts *Options) {
		access, err := browseraccess.NewService(store, "https://login.example.test")
		if err != nil {
			t.Fatal(err)
		}
		opts.BrowserAccess = &BrowserAccessHandlers{Access: access}
	})
	type link struct{ path, key string } // a tunnel or preview, and its one key
	place := func(alias, team string) (links [2]link) {
		t.Helper()
		machine, preview, tunnel := "mch_"+uuid.NewString(), "prv_"+uuid.NewString(), "tun_"+uuid.NewString()
		f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, f.user)
		f.exec(t, `INSERT INTO user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled)
 VALUES($1,$2,nullif($3,''),$1,$4,'linux','amd64','/w','online','occupied',true,1,true)`, machine, f.user, team, alias)
		f.exec(t, `INSERT INTO preview_leases(id,endpoint,account_id,actor_id,owner_team_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline)
 VALUES($1,$2,$3,$3,nullif($4,''),$5,'s','foreground','http','127.0.0.1:3000','private',now()+interval '1 hour')`, preview, "https://"+strings.ReplaceAll(uuid.NewString(), "-", "")+".example.test", f.user, team, machine)
		endpoint := testutil.EndpointID(tunnel)
		host := testutil.EndpointLabel(endpoint) + ".example.test"
		f.exec(t, `INSERT INTO tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,nullif($3,''),$1,$4,$5,$6,$2)`, tunnel, f.user, team, endpoint, "https://"+host, machine)
		f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at)
 VALUES($1,$2,'web',1,'http','managed',$4,'http','127.0.0.1:3000','not_applicable',1,'active',$3,$3,now(),now())`, "route_"+uuid.NewString(), tunnel, f.user, host)
		for i, of := range [][2]string{{"tunnel", tunnel}, {"preview", preview}} {
			key := "accesskey_" + uuid.NewString()
			f.exec(t, `INSERT INTO access_keys(id,token_hash,resource_kind,resource_id,name,created_by,created_at) VALUES($1,sha256(convert_to($1,'UTF8')),$2,$3,'hook',$4,now())`, key, of[0], of[1], f.user)
			if team != "" {
				f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,$2,$3,$4,true)`, team, of[0], of[1], f.user)
				f.exec(t, `INSERT INTO team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,$3,$4,'use',1,true)`, team, f.user, of[0], of[1])
			}
			links[i] = link{"/v1/" + of[0] + "s/" + of[1] + "/access-keys", key}
		}
		return links
	}
	// Only a paid team's links are managed at all.
	f.exec(t, `INSERT INTO billing_workspaces(id,team_id,state,period_start,period_end) VALUES('team:'||$1,$1,'active',now()-interval '1 hour',now()+interval '1 hour')`, f.teams[0])
	personal, unnamed, team := place("named", ""), place("unnamed", ""), place("shared", f.teams[0])

	// same reports that a request answers like one for a thing nothing has.
	same := func(name, bearer, method, path, missing string) {
		t.Helper()
		status, code, body := f.do(t, method, path, bearer, "")
		wantStatus, wantCode, _ := f.do(t, method, missing, bearer, "")
		if status < 400 || status != wantStatus || code != wantCode || strings.Contains(body, "hook") {
			t.Errorf("%s: %s %s = %d %s, a missing one %d %s", name, method, path, status, body, wantStatus, wantCode)
		}
	}
	outside := func(name string, credentials map[string]string, own, other [2]link) {
		t.Helper()
		for as, bearer := range credentials {
			for i := range other {
				kind := other[i].path[:strings.LastIndexByte(strings.TrimSuffix(other[i].path, "/access-keys"), '/')+1]
				missing := kind + "x_" + uuid.NewString() + "/access-keys"
				same(name+", "+as, bearer, http.MethodGet, other[i].path, missing)
				same(name+", "+as, bearer, http.MethodDelete, other[i].path+"/"+other[i].key, missing+"/"+other[i].key)
				same(name+", "+as, bearer, http.MethodDelete, own[i].path+"/"+other[i].key, own[i].path+"/accesskey_"+uuid.NewString())
			}
		}
	}
	mine := f.credentials(t, workspace.Scope{ID: "personal"})
	pinned := workspace.Scope{ID: f.teams[0], TeamID: f.teams[0]}
	teams := f.credentials(t, pinned)
	outside("a team's token", teams, team, personal)
	outside("another team's token", f.credentials(t, workspace.Scope{ID: f.teams[1], TeamID: f.teams[1]}), personal, team)
	outside("a personal token", mine, personal, team)
	_, secret, err := f.tokens.Create(t.Context(), f.user, workspace.Scope{ID: "personal"}, apitokens.CreateInput{Name: "scoped",
		Scope: json.RawMessage(`[{"dst":["machine:named"],"allow":["tunnel_manage","preview_manage"]}]`)}, "")
	if err != nil {
		t.Fatal(err)
	}
	scoped := map[string]string{"token": secret, "pb session": f.session(t, secret)}
	outside("a scoped token", scoped, personal, unnamed)

	// The same person's credentials that do cover a link read its keys, so the refusals above are the credential's.
	reads := func(name, bearer string, links [2]link) {
		t.Helper()
		for _, l := range links {
			if status, _, body := f.do(t, http.MethodGet, l.path, bearer, ""); status != http.StatusOK || !strings.Contains(body, l.key) {
				t.Errorf("%s: GET %s = %d %s", name, l.path, status, body)
			}
		}
	}
	for as := range mine {
		reads("personal, "+as, mine[as], personal)
		reads("personal, "+as, mine[as], unnamed)
		reads("scoped, "+as, scoped[as], personal)
		reads("the team's, "+as, teams[as], team)
	}
	// By its own id a key is seen with its link.
	devices := auth.NewDeviceService(f.store, audit.NewWriter(f.store), config.Default().CLIAuth, []string{"test-key"})
	for key, want := range map[string]bool{team[0].key: true, team[1].key: true, personal[0].key: false, personal[1].key: false, "accesskey_none": false} {
		if sees, err := devices.CredentialSees(workspace.WithPin(t.Context(), pinned), f.user, "access_key", key); err != nil || sees != want {
			t.Errorf("a request pinned to the team sees %s = %v %v, want %v", key, sees, err, want)
		}
	}
	var left int
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM access_keys WHERE created_by=$1`, f.user).Scan(&left); err != nil || left != 6 {
		t.Fatalf("%d of 6 keys left: %v", left, err)
	}
	for bearer, links := range map[string][2]link{mine["token"]: personal, teams["token"]: team} {
		for _, l := range links {
			if status, _, body := f.do(t, http.MethodDelete, l.path+"/"+l.key, bearer, ""); status != http.StatusNoContent {
				t.Errorf("DELETE a covered key = %d %s", status, body)
			}
		}
	}
}
