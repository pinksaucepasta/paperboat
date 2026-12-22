package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Every list and read made with a scoped API token, directly or through a pb session made from it, shows only what the
// scope covers; anything else answers like a thing that does not exist.
func TestScopedAPITokenSeesOnlyItsScope(t *testing.T) {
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
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	s := fmt.Sprint(time.Now().UnixNano())
	user := "sv_user_" + s
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	phone, phoneSession := "machine_"+uuid.NewString(), "app_"+uuid.NewString()
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','outside-phone','app','android','{machines:connect}','active',now(),now())`, phoneSession, user)
	exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'outside-phone','android',now())`, phone, user, phoneSession)
	service := machineservices.New(store, "local.example.test")
	type host struct{ id, terminal, preview, tunnel, lan, port string }
	hosts := map[string]host{}
	for i, name := range []string{"inside", "outside"} {
		h := host{id: "mch_" + uuid.NewString(), terminal: "umts_" + uuid.NewString(), preview: "prv_" + uuid.NewString(), tunnel: "tun_" + uuid.NewString()}
		exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, h.id, user)
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,1,true,'{terminal_host,file_receive}','{terminal_host,file_receive}')`, h.id, user, name)
		exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,launch_cwd,desired_state,runtime_state) VALUES($1,$2,$3,$4,'/w','open','running')`, h.terminal, h.id, user, name+"-shell")
		exec(`INSERT INTO paperboat.preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline)
 VALUES($1,$2,$3,$3,$4,'s','foreground','http','127.0.0.1:3000','private',now()+interval '1 hour')`, h.preview, "https://"+strings.ReplaceAll(h.preview[4:], "-", "")+".example.test", user, h.id)
		exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$3,$4,$5,$6,$2)`, h.tunnel, user, name+"-web", testutil.EndpointID(h.tunnel), "https://"+testutil.EndpointLabel(testutil.EndpointID(h.tunnel))+".example.test", h.id)
		exec(`INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at) VALUES($1,$2,$3,$4,$5,'rule',1,now())`, "rec_"+uuid.NewString(), "personal:"+user, h.id, name, h.terminal)
		snapshot := wire.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-012345678901", StartedAt: time.Now().UTC().Add(-time.Minute), Generation: 1,
			Services: []wire.Port{{Port: 3000, AddressFamily: "ipv4"}, {Port: 8080, AddressFamily: "ipv4"}}}
		if _, err := service.RecordMachineServices(ctx, h.id, h.id, snapshot, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		for _, in := range []wire.ServicePublish{{Kind: wire.KindHost, Name: name + "-nas", Target: fmt.Sprintf("192.168.1.%d", 10+i), Ports: "22", MachineID: h.id}, {Kind: wire.KindPort, Name: name + "-app", Port: 8080, MachineID: h.id}} {
			published, err := service.PublishService(ctx, user, workspace.Scope{ID: "personal"}, in)
			if err != nil {
				t.Fatal(err)
			}
			if in.Kind == wire.KindHost {
				h.lan = published.ID
			} else {
				h.port = published.ID
			}
		}
		hosts[name] = h
	}
	team := "outside-team-" + s
	exec(`INSERT INTO paperboat.teams(team_id,display_name,owner_account,generation) VALUES($1,$1,$2,1)`, team, user)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, user)
	exec(`INSERT INTO paperboat.user_transfer_destination_defaults(user_id,machine_id) VALUES($1,$2)`, user, hosts["outside"].id)

	writer := audit.NewWriter(store)
	tokens := apitokens.New(store, writer, config.Default().APITokens, "test-encryption-key-0123456789abcdef")
	create := func(name, scope string) (string, string) {
		t.Helper()
		in := apitokens.CreateInput{Name: name}
		if scope != "" {
			in.Scope = json.RawMessage(scope)
		}
		token, secret, err := tokens.Create(ctx, user, workspace.Scope{ID: "personal"}, in, "")
		if err != nil {
			t.Fatal(err)
		}
		return token.ID, secret
	}
	handler := NewRouter(Options{Config: config.Default(), Auth: auth.NewService(store, writer, nil, []string{"test-api-token-key"}, false),
		DeviceAuth: auth.NewDeviceService(store, writer, config.Default().CLIAuth, []string{"test-api-token-session-key"}),
		Workspaces: workspace.New(store), APITokens: tokens, Machines: usermachines.New(store, writer, usermachines.Policy{}, nil), MachineServices: service,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	do := func(method, path, bearer, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "key-"+uuid.NewString())
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	session := func(secret string) string {
		t.Helper()
		status, out := do(http.MethodPost, "/v1/auth/api-token-sessions", secret, `{"client_label":"ci","device_type":"server","os":"linux"}`)
		var body struct {
			Data struct {
				AccessToken string `json:"access_token"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(out), &body) != nil || body.Data.AccessToken == "" {
			t.Fatalf("session = %d %s", status, out)
		}
		return body.Data.AccessToken
	}
	scope := `[{"dst":["machine:inside"],"allow":["terminal","exec","files","preview_manage","tunnel_manage"]},{"dst":["machine:inside"],"allow":["private_access"],"ports":["8080"]},{"dst":["service:inside/inside-nas"],"allow":["private_access"]}]`
	scopedID, scoped := create("scoped", scope)
	_, free := create("free", "")
	execID, execOnly := create("exec-only", `[{"dst":["machine:inside"],"allow":["exec"]}]`)
	in, out := hosts["inside"], hosts["outside"]

	lists := []string{"/v1/machines", "/v1/terminal-sessions", "/v1/services", "/v1/machine-services", "/v1/transfer-destination-default", "/v1/workspaces/personal/api-tokens", "/v1/workspaces",
		"/v1/machines?q=outside", "/v1/services?q=outside", "/v1/machines/" + in.id + "/terminal-sessions"}
	outsideNames := []string{"outside", phone, out.id, out.terminal, out.lan, out.port, "192.168.1.11"}
	for name, bearer := range map[string]string{"token": scoped, "pb session": session(scoped)} {
		for _, path := range lists {
			status, body := do(http.MethodGet, path, bearer, "")
			if status != http.StatusOK {
				t.Errorf("%s: GET %s = %d %s", name, path, status, body)
			}
			for _, secret := range outsideNames {
				if strings.Contains(body, secret) {
					t.Errorf("%s: GET %s names %q: %s", name, path, secret, body)
				}
			}
		}
		for path, want := range map[string]string{"/v1/machines": in.id, "/v1/terminal-sessions": in.terminal, "/v1/services": "inside-nas", "/v1/machine-services": in.id} {
			if _, body := do(http.MethodGet, path, bearer, ""); !strings.Contains(body, want) {
				t.Errorf("%s: GET %s leaves out what the scope covers (%s): %s", name, path, want, body)
			}
		}
		// The creator's other workspaces cannot be selected either.
		for _, path := range []string{"/v1/machines", "/v1/services", "/v1/terminal-sessions"} {
			if status, body := do(http.MethodGet, path+"?workspace="+team, bearer, ""); status != http.StatusForbidden || !strings.Contains(body, "workspace_unavailable") {
				t.Errorf("%s: GET %s in another workspace = %d %s", name, path, status, body)
			}
		}
		// On a machine it sees, the token learns what the scope gives, not what its creator may do there.
		var machine struct{ Data usermachines.UserMachine }
		if _, body := do(http.MethodGet, "/v1/machines/"+in.id, bearer, ""); json.Unmarshal([]byte(body), &machine) != nil || machine.Data.CanManage ||
			strings.Join(machine.Data.Permissions, " ") != "terminal exec files preview_manage tunnel_manage private_access" {
			t.Errorf("%s: the machine = %s", name, body)
		}
		if _, body := do(http.MethodGet, "/v1/machines/summary", bearer, ""); !strings.Contains(body, `"total":1`) {
			t.Errorf("%s: the summary counts machines outside the scope: %s", name, body)
		}
		// A port the scope leaves out is not offered.
		if _, body := do(http.MethodGet, "/v1/machine-services", bearer, ""); strings.Contains(body, `"port":3000`) || !strings.Contains(body, `"port":8080`) {
			t.Errorf("%s: ports: %s", name, body)
		}
		// Outside the scope and nonexistent answer the same, on every method.
		support := func(body string) string {
			var e struct {
				Error struct{ Code, Message string }
			}
			_ = json.Unmarshal([]byte(body), &e)
			return e.Error.Code + ": " + e.Error.Message
		}
		descriptor := `{"schema":"paperboat.exec-descriptor-request/v1","operation_id":"op"}`
		for _, c := range []struct{ method, path, outside, missing, body string }{
			{"GET", "/v1/machines/%s", out.id, "mch_" + uuid.NewString(), ""},
			{"GET", "/v1/machines/%s/terminal-sessions", out.id, "mch_" + uuid.NewString(), ""},
			{"GET", "/v1/machines/%s/exit-node", out.id, "mch_" + uuid.NewString(), ""},
			{"GET", "/v1/machines/%s/front-desk", out.id, "mch_" + uuid.NewString(), ""},
			{"GET", "/v1/machines/%s/update-status", out.id, "mch_" + uuid.NewString(), ""},
			{"GET", "/v1/terminal-sessions/%s/sharing", out.terminal, "umts_" + uuid.NewString(), ""},
			{"GET", "/v1/terminal-sessions/%s/transfer-destination", out.terminal, "umts_" + uuid.NewString(), ""},
			{"GET", "/v1/services/%s/hosts", out.lan, uuid.NewString(), ""},
			{"POST", "/v1/machines/%s/terminal-sessions", out.id, "mch_" + uuid.NewString(), `{"name":"x"}`},
			{"POST", "/v1/machines/%s/exec-descriptor", out.id, "mch_" + uuid.NewString(), descriptor},
			{"POST", "/v1/machines/%s/ssh-descriptor", out.id, "mch_" + uuid.NewString(), descriptor},
			{"POST", "/v1/machines/%s/file-transfer-descriptor", out.id, "mch_" + uuid.NewString(), descriptor},
			{"POST", "/v1/machines/%s/connection-descriptor", out.id, "mch_" + uuid.NewString(), descriptor},
			{"POST", "/v1/machines/%s/ssh-certificate", out.id, "mch_" + uuid.NewString(), descriptor},
			{"POST", "/v1/machines/%s/events/wait", out.id, "mch_" + uuid.NewString(), `{"topics":{"inventory":0}}`},
		} {
			a, bodyA := do(c.method, fmt.Sprintf(c.path, c.outside), bearer, c.body)
			b, bodyB := do(c.method, fmt.Sprintf(c.path, c.missing), bearer, c.body)
			if a != b || support(bodyA) != support(bodyB) || a < 400 && !strings.HasSuffix(c.path, "transfer-destination") { // an unset destination is a 200 answer
				t.Errorf("%s: %s %s: outside the scope %d %s, missing %d %s", name, c.method, c.path, a, bodyA, b, bodyB)
			}
		}
		if status, body := do(http.MethodGet, "/v1/machines/"+in.id, bearer, ""); status != http.StatusOK {
			t.Errorf("%s: a machine in the scope = %d %s", name, status, body)
		}
		if status, _ := do(http.MethodGet, "/v1/environment-vault", bearer, ""); status != http.StatusForbidden && status != http.StatusNotFound {
			t.Errorf("%s: environment without an env entry = %d", name, status)
		}
	}
	// The refusal is in the creator's log, though the token was told of no such machine.
	var refusals int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='machine.access_denied' AND resource_id=$1 AND actor_user_id=$2 AND metadata->>'reason'='outside_token_scope'`, out.id, user).Scan(&refusals); err != nil || refusals == 0 {
		t.Errorf("%d refusals recorded %v", refusals, err)
	}
	// A machine in the scope, but not its terminals: none listed.
	if status, body := do(http.MethodGet, "/v1/terminal-sessions", execOnly, ""); status != http.StatusOK || strings.Contains(body, in.terminal) {
		t.Errorf("exec-only: terminals = %d %s", status, body)
	}
	if status, body := do(http.MethodGet, "/v1/machines/"+in.id+"/terminal-sessions", execOnly, ""); status != http.StatusOK || strings.Contains(body, in.terminal) {
		t.Errorf("exec-only: the machine's terminals = %d %s", status, body)
	}
	// A service entry opens exactly the port it names on its machine, and nothing else there.
	for name, c := range map[string]struct {
		scope string
		wide  bool // every machine's services
	}{
		"one service":            {`[{"dst":["service:inside/inside-app"],"allow":["private_access"]}]`, false},
		"a machine's services":   {`[{"dst":["service:inside/*"],"allow":["private_access"]}]`, false},
		"every machine's":        {`[{"dst":["service:*"],"allow":["private_access"]}]`, true},
		"one service, its ports": {`[{"dst":["service:inside/inside-app"],"allow":["private_access"],"ports":["8080"]}]`, false},
	} {
		id, bearer := create("svc-"+strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(name, " ", "-"), "'", ""), ",", ""), c.scope)
		for _, want := range []struct {
			machine, capability string
			port                any
			allowed             bool
		}{{in.id, "private_access", 8080, true}, {in.id, "private_access", 3000, false}, {in.id, "private_access", 22, false}, {in.id, "private_access", nil, false},
			{in.id, "exec", nil, false}, {in.id, "exec", 8080, false}, {out.id, "private_access", 8080, c.wide}, {out.id, "private_access", 3000, false}} {
			var got bool
			if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.api_token_scope_allows($1,$2,$3,$4::integer)`, id, want.machine, want.capability, want.port).Scan(&got); err != nil || got != want.allowed {
				t.Errorf("%s: %s %v on %s = %v %v, want %v", name, want.capability, want.port, map[bool]string{true: "inside", false: "outside"}[want.machine == in.id], got, err, want.allowed)
			}
		}
		if _, body := do(http.MethodGet, "/v1/machine-services", bearer, ""); strings.Contains(body, `"port":3000`) || !strings.Contains(body, `"port":8080`) || strings.Contains(body, out.id) != c.wide {
			t.Errorf("%s: ports = %s", name, body)
		}
		var machine struct{ Data usermachines.UserMachine }
		if _, body := do(http.MethodGet, "/v1/machines/"+in.id, bearer, ""); json.Unmarshal([]byte(body), &machine) != nil || strings.Join(machine.Data.Permissions, " ") != "private_access" || machine.Data.WorkspaceRoot != "" {
			t.Errorf("%s: the machine = %s", name, body)
		}
	}
	// No scope covers a phone, not even one for every machine: it is in no list or count and its id answers like a missing one.
	_, everyMachine := create("every-machine", `[{"dst":["machine:*"],"allow":["terminal","exec","files"]}]`)
	for name, bearer := range map[string]string{"token": everyMachine, "pb session": session(everyMachine)} {
		if status, body := do(http.MethodGet, "/v1/machines", bearer, ""); status != http.StatusOK || !strings.Contains(body, out.id) || strings.Contains(body, phone) {
			t.Errorf("every machine, %s: the list = %d %s", name, status, body)
		}
		if _, body := do(http.MethodGet, "/v1/machines/summary", bearer, ""); !strings.Contains(body, `"total":2`) {
			t.Errorf("every machine, %s: the summary counts the phone: %s", name, body)
		}
		for path, method := range map[string]string{"/v1/machines/%s": http.MethodGet, "/v1/machines/%s/exec-descriptor": http.MethodPost, "/v1/machines/%s/file-transfer-descriptor": http.MethodPost} {
			request := ""
			if method == http.MethodPost {
				request = `{"schema":"paperboat.exec-descriptor-request/v1","operation_id":"op"}`
			}
			code := func(id string) string {
				status, body := do(method, fmt.Sprintf(path, id), bearer, request)
				if status < 400 || strings.Contains(body, "phone") {
					t.Errorf("every machine, %s: %s %s = %d %s", name, method, path, status, body)
				}
				var e struct {
					Error struct{ Code, Message string }
				}
				_ = json.Unmarshal([]byte(body), &e)
				return fmt.Sprint(status, e.Error)
			}
			if a, b := code(phone), code("machine_"+uuid.NewString()); a != b {
				t.Errorf("every machine, %s: %s: the phone %s, missing %s", name, path, a, b)
			}
		}
	}
	// An unscoped token sees what its creator sees.
	for path, want := range map[string]string{"/v1/machines": out.id, "/v1/terminal-sessions": out.terminal, "/v1/services": "outside-nas", "/v1/machines?platform=android": "outside-phone", "/v1/machines/" + phone: "outside-phone", "/v1/machine-services": out.id, "/v1/transfer-destination-default": out.id} {
		if status, body := do(http.MethodGet, path, free, ""); status != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("unscoped: GET %s = %d without %s: %s", path, status, want, body)
		}
	}

	// Previews, tunnels and recordings: their stores filter by the token of the request.
	previews, err := previewtunnelstore.New(store)
	if err != nil {
		t.Fatal(err)
	}
	tunnels, err := tunnelv1.NewRepository(store)
	if err != nil {
		t.Fatal(err)
	}
	recorded := recordings.New(store, config.Default().Recordings, nil, "")
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	for _, c := range []struct {
		name  string
		ctx   context.Context
		items int
		recs  int
	}{
		{"signed in", personal, 2, 2},
		{"scoped", auth.WithScopedToken(personal, scopedID), 1, 0},
		{"exec only", auth.WithScopedToken(personal, execID), 0, 0},
	} {
		leases, err := previews.ListPreviewLeasesV1(c.ctx, previewtunnelstore.ListPreviewLeasesV1Input{AccountID: user, Limit: 1})
		if err != nil || len(leases) != min(c.items, 1) || c.items == 1 && leases[0].ID != in.preview {
			t.Errorf("%s: previews %+v %v", c.name, leases, err)
		}
		if n, err := previews.CountPreviewLeasesV1(c.ctx, user); err != nil || n != c.items {
			t.Errorf("%s: %d previews %v, want %d", c.name, n, err, c.items)
		}
		found, err := tunnels.List(c.ctx, user, nil, 1)
		if err != nil || len(found) != min(c.items, 1) || c.items == 1 && found[0].ID != in.tunnel {
			t.Errorf("%s: tunnels %+v %v", c.name, found, err)
		}
		if n, err := tunnels.Count(c.ctx, user); err != nil || n != c.items {
			t.Errorf("%s: %d tunnels %v, want %d", c.name, n, err, c.items)
		}
		if list, err := recorded.List(c.ctx, user, "personal", recordings.Filter{}); err != nil || int(list.Total) != c.recs || len(list.Recordings) != c.recs {
			t.Errorf("%s: recordings %+v %v, want %d", c.name, list, err, c.recs)
		}
	}
	sees := func(kind, id string, want bool) {
		t.Helper()
		var got bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.api_token_scope_sees_item($1,$2,$3)`, scopedID, kind, id).Scan(&got); err != nil || got != want {
			t.Errorf("scope sees %s %s = %v %v, want %v", kind, id, got, err, want)
		}
	}
	sees("preview", in.preview, true)
	sees("preview", out.preview, false)
	sees("tunnel", in.tunnel, true)
	sees("tunnel", out.tunnel, false)
	// Revoked, the token sees nothing.
	exec(`UPDATE paperboat.api_tokens SET revoked_at=now(),revoked_by=account_id WHERE id=$1`, scopedID)
	sees("machine", in.id, false)
	sees("preview", in.preview, false)
}

// The id a hidden item is replaced by keeps its form and is never the item's own.
func TestMissingIDKeepsTheForm(t *testing.T) {
	id := "mch_" + uuid.NewString()
	got := missingID(id)
	if got == id || !strings.HasPrefix(got, "mch_") || uuid.Validate(got[4:]) != nil {
		t.Fatalf("%s -> %s", id, got)
	}
}
