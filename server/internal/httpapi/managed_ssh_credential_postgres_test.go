package httpapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// An SSH certificate is a login: an API token gets one only for a machine of its workspace on which its scope allows
// managed SSH, a recipe session only inside its reach. The host refuses one already issued when the token expires.
func TestSSHCertificateIsHeldToTheTokenAndTheRecipe(t *testing.T) {
	var service *managedssh.Service
	f := newTokenWorkspaceFixture(t, func(store *db.DB, opts *Options) {
		repository, err := managedssh.NewSQLRepository(store, audit.NewWriter(store))
		if err != nil {
			t.Fatal(err)
		}
		if service, err = managedssh.NewService(repository, managedssh.CertificateConfig{EncryptionKey: "test-encryption-key-0123456789abcdef", Validity: time.Hour}); err != nil {
			t.Fatal(err)
		}
		opts.ManagedSSH = service
	})
	machines := map[string]string{}
	for _, name := range []string{"web", "db"} {
		id := "mch_" + uuid.NewString()
		machines[name] = id
		f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, id, f.user)
		f.exec(t, `INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled)
 VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,1,true)`, id, f.user, name)
		f.exec(t, `INSERT INTO machine_ssh_targets(user_machine_id,machine_generation,os_user,created_at,updated_at) VALUES($1,1,'deploy',now(),now())`, id)
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"machine_generation": 1, "public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))})
	create := func(name string, ws workspace.Scope, scope string) (string, string) {
		t.Helper()
		in := apitokens.CreateInput{Name: name}
		if scope != "" {
			in.Scope = json.RawMessage(scope)
		}
		token, secret, err := f.tokens.Create(t.Context(), f.user, ws, in, "")
		if err != nil {
			t.Fatal(err)
		}
		return token.ID, f.session(t, secret)
	}
	personal, team := workspace.Scope{ID: "personal"}, workspace.Scope{ID: f.teams[0], TeamID: f.teams[0]}
	_, unscoped := create("unscoped", personal, "")
	_, other := create("other", team, "")
	_, execOnly := create("exec-only", personal, `[{"dst":["machine:web"],"allow":["exec"]}]`)
	webToken, web := create("web-ssh", personal, `[{"dst":["machine:web"],"allow":["managed_ssh"]}]`)
	for _, c := range []struct {
		name, bearer, machine string
		status                int
		code                  string
	}{
		{"unscoped token", unscoped, "db", http.StatusOK, ""},
		{"token of another workspace", other, "web", http.StatusNotFound, "not_found"},
		{"scope without SSH", execOnly, "web", http.StatusForbidden, "outside_token_scope"},
		{"scope of another machine", web, "db", http.StatusNotFound, "not_found"},
		{"scope with SSH", web, "web", http.StatusOK, ""},
	} {
		if status, code, out := f.do(t, http.MethodPost, "/v1/machines/"+machines[c.machine]+"/ssh-certificate", c.bearer, string(body)); status != c.status || code != c.code {
			t.Errorf("%s: certificate for %s = %d %s, want %d %s", c.name, c.machine, status, out, c.status, c.code)
		}
	}

	refused := func() int {
		t.Helper()
		set, err := service.TrustedUserCAs(t.Context(), managedssh.UserCAsRequest{ActorUserID: f.user, UserMachineID: machines["web"], MachineGeneration: 1, Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		return len(set.RevokedKeyIDs)
	}
	if got := refused(); got != 0 {
		t.Fatalf("the host refuses %d certificates of live credentials", got)
	}
	f.exec(t, `UPDATE api_tokens SET created_at=now()-interval '2 days',expires_at=now()-interval '1 minute' WHERE id=$1`, webToken)
	if got := refused(); got != 1 {
		t.Fatalf("the host refuses %d certificates after the token expired, want 1", got)
	}

	// A recipe session: its own machine always, another one only inside the reach (none here).
	recipe, session := "rcp_"+uuid.NewString(), "session_"+uuid.NewString()
	f.exec(t, `INSERT INTO recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES($1,$1,$2,'ssh','','{}'::jsonb,sha256(convert_to($1,'UTF8')),now()+interval '1 hour')`, recipe, f.user)
	f.exec(t, `INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,recipe_id,user_machine_id) VALUES($1,$2,'paperboat','recipe','server','linux','{machines:connect}','active',now(),now(),$3,$4)`, session, f.user, recipe, machines["web"])
	client := auth.ClientPrincipal{SessionID: session, RecipeID: recipe, MachineID: machines["web"], User: auth.User{ID: f.user}}
	for name, want := range map[string]int{"web": http.StatusOK, "db": http.StatusForbidden} {
		request := httptest.NewRequestWithContext(clientContext(t.Context(), client), http.MethodPost, "/v1/machines/"+machines[name]+"/ssh-certificate", strings.NewReader(string(body)))
		request.SetPathValue("machine_id", machines[name])
		recorder := httptest.NewRecorder()
		managedSSHCertificate(service)(recorder, request)
		if recorder.Code != want || want == http.StatusForbidden && !strings.Contains(recorder.Body.String(), "outside_recipe_reach") {
			t.Errorf("recipe session: certificate for %s = %d %s, want %d", name, recorder.Code, recorder.Body, want)
		}
	}
}
