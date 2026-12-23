package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth/mcpauthtest"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// mcpFixture is a hosted MCP endpoint on PostgreSQL with one account that holds a browser session (the console), a CLI
// login and an AuthKit access token (the agent), and one online machine.
type mcpFixture struct {
	t          *testing.T
	store      *db.DB
	handler    http.Handler
	server     *httptest.Server
	issuer     *mcpauthtest.Issuer
	revoker    *recordingRevoker
	tokens     *apitokens.Service
	authorizer *mcpauth.Authorizer
	cfg        config.Config
	resource   string
	user       string
	subject    string
	machine    string
	cookies    []*http.Cookie
	cliToken   string
	mcpToken   string
	claims     map[string]any
	suffix     string
}

func newMCPFixture(t *testing.T, tune func(*config.Config)) *mcpFixture {
	t.Helper()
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
	f := &mcpFixture{t: t, store: store, suffix: fmt.Sprint(time.Now().UnixNano())}
	f.subject = "user_workos_" + f.suffix
	f.issuer = mcpauthtest.New(t)
	f.cfg = config.Default()
	f.cfg.HTTP.PublicBaseURL = "https://api.example.test"
	f.cfg.HTTP.BrowserLoginOrigin = "https://console.example.test"
	f.cfg.MCP.AuthorizationServer = f.issuer.URL
	if tune != nil {
		tune(&f.cfg)
	}
	f.resource = MCPResource(f.cfg)
	writer := audit.NewWriter(store)
	f.revoker = &recordingRevoker{}
	f.authorizer = &mcpauth.Authorizer{DB: store, Audit: writer, Revoker: f.revoker, MaxAge: f.cfg.MCP.MaxAuthorizationAge,
		ApprovalTTL: f.cfg.MCP.ApprovalTTL, MaxPendingApprovals: f.cfg.MCP.MaxPendingApprovals}
	f.tokens = apitokens.New(store, writer, f.cfg.APITokens, "test-encryption-key-0123456789abcdef")
	const sessionKey = "test-mcp-session-key"
	router := NewRouter(Options{Config: f.cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:       auth.NewService(store, writer, testauth.FakeSignInVerifier{}, []string{"test-mcp-key"}, true, "https://login.example.test"),
		DeviceAuth: auth.NewDeviceService(store, writer, f.cfg.CLIAuth, []string{sessionKey}),
		Workspaces: workspace.New(store), Machines: usermachines.New(store, writer, usermachines.Policy{}, nil), APITokens: f.tokens,
		MCPVerifier: mcpauth.NewVerifier(f.issuer.URL, f.resource, nil), MCPAuthorizer: f.authorizer, MCPAgents: f.authorizer})
	f.handler = authTestOriginHandler{next: router} // the console
	f.server = httptest.NewServer(router)           // an agent, which sends no Origin
	t.Cleanup(f.server.Close)

	// The console session creates the account (its WorkOS subject is the AuthKit token's subject).
	email := "mcp_" + f.suffix + "@example.test"
	f.cookies = loginCookies(t, f.handler, f.subject+":"+email+":Agent Owner")
	f.user = userIDByEmail(t, store, email)
	f.machine = "mcp_machine_" + f.suffix
	f.exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, f.machine, f.user)
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'mcp-host','linux','amd64','/workspace','online','occupied',true,1)`, f.machine, f.user)
	f.cliToken = "cli-token-" + f.suffix
	mac := hmac.New(sha256.New, []byte(sessionKey))
	mac.Write([]byte(f.cliToken))
	f.exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','mcp test','desktop','linux',ARRAY['machines:read','account:read'],'active',now(),now())`, "mcp-cli-"+f.suffix, f.user)
	f.exec(`INSERT INTO cli_access_tokens(token_hash,cli_client_session_id,expires_at,created_at) VALUES($1,$2,now()+interval '1 hour',now())`, hex.EncodeToString(mac.Sum(nil)), "mcp-cli-"+f.suffix)
	f.claims = f.issuer.Claims(f.subject, f.resource)
	f.mcpToken = f.issuer.Token(t, f.claims)
	return f
}

func (f *mcpFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatalf("%v\n%s", err, query)
	}
}

// connect opens an MCP session as the agent (the SDK client sends initialize with its own name first).
func (f *mcpFixture) connect(token, clientName string) *mcp.ClientSession {
	f.t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: "1"}, nil)
	session, err := client.Connect(f.t.Context(), &mcp.StreamableClientTransport{Endpoint: f.server.URL + mcpPath, HTTPClient: &http.Client{Transport: bearerTransport{token}}, MaxRetries: -1}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = session.Close() })
	return session
}

// call runs one tool and returns whether it failed and its text.
func (f *mcpFixture) call(session *mcp.ClientSession, tool string, args map[string]any) (isError bool, text string) {
	f.t.Helper()
	result, err := session.CallTool(f.t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		f.t.Fatalf("%s: %v", tool, err)
	}
	if len(result.Content) > 0 {
		if c, ok := result.Content[0].(*mcp.TextContent); ok {
			text = c.Text
		}
	}
	return result.IsError, text
}

// api sends one request to the REST API: as the console (cookies and CSRF), or with a bearer token.
func (f *mcpFixture) api(method, path, body string, cookies bool, bearer string) (int, map[string]any) {
	f.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	if cookies {
		addCookies(req, f.cookies)
		if method != http.MethodGet {
			req.Header.Set(auth.CSRFHeaderName, csrfCookie(f.t, f.cookies))
		}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// toolsets sets the agent's write toolsets as the person does in the console.
func (f *mcpFixture) toolsets(names ...string) {
	f.t.Helper()
	if names == nil {
		names = []string{}
	}
	body, _ := json.Marshal(map[string]any{"write_toolsets": names})
	if status, out := f.api(http.MethodPatch, "/v1/mcp-clients/"+f.claims["sid"].(string), string(body), true, ""); status != http.StatusOK {
		f.t.Fatalf("grant %v = %d %v", names, status, out)
	}
}

// activity lists the account's "agents" activity, newest first.
func (f *mcpFixture) activity() []activity.Event {
	f.t.Helper()
	page, err := activity.New(f.store, f.cfg.Business).List(f.t.Context(), f.user, workspace.Scope{ID: "personal"}, activity.Query{Area: "agents", Limit: 200})
	if err != nil {
		f.t.Fatal(err)
	}
	return page.Items
}

func (f *mcpFixture) events(action string) []activity.Event {
	var out []activity.Event
	for _, e := range f.activity() {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

var approvalLink = regexp.MustCompile(`https://console\.example\.test/settings/agents/approvals/(mcpappr_[0-9a-f-]+)`)

func (f *mcpFixture) approvalID(text string) string {
	f.t.Helper()
	m := approvalLink.FindStringSubmatch(text)
	if m == nil {
		f.t.Fatalf("no approval link in %q", text)
	}
	return m[1]
}

// availability is the mode the machine was last asked for, "" when never.
func (f *mcpFixture) availability() string {
	f.t.Helper()
	status, out := f.api(http.MethodGet, "/v1/machines/"+f.machine, "", true, "")
	if status != http.StatusOK {
		f.t.Fatalf("machine = %d %v", status, out)
	}
	policy, _ := out["data"].(map[string]any)["availability"].(map[string]any)
	if version, _ := policy["desired_version"].(float64); version == 0 {
		return ""
	}
	return fmt.Sprint(policy["desired_mode"])
}

func (f *mcpFixture) machineState() string {
	f.t.Helper()
	var state string
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT state FROM user_machines WHERE id=$1`, f.machine).Scan(&state); err != nil {
		f.t.Fatal(err)
	}
	return state
}

// Writes are off when an agent connects, only the person's browser session turns a toolset on, the grant is read on
// every call, a refusal names the toolset and where to grant it, and every call is in the "agents" activity.
func TestHostedMCPWritesFollowThePersonsGrants(t *testing.T) {
	f := newMCPFixture(t, nil)
	session := f.connect(f.mcpToken, "Test Agent")
	sid := f.claims["sid"].(string)
	awake := func(on bool) map[string]any { return map[string]any{"machine": "mcp-host", "keep_awake": on} }

	isError, text := f.call(session, "machine_update", awake(true))
	if !isError || !strings.Contains(text, `"machines"`) || !strings.Contains(text, "https://console.example.test/settings/agents") || f.availability() != "" {
		t.Fatalf("write with its toolset off = %v %q (%q)", isError, text, f.availability())
	}

	// An agent cannot grant itself writes: not with the MCP token, the CLI login, and not without sign-in.
	grant := `{"write_toolsets":["machines"]}`
	for name, bearer := range map[string]string{"MCP token": f.mcpToken, "CLI token": f.cliToken, "nothing": ""} {
		if status, _ := f.api(http.MethodPatch, "/v1/mcp-clients/"+sid, grant, false, bearer); status != http.StatusUnauthorized && status != http.StatusForbidden {
			t.Errorf("PATCH with %s = %d, want a refusal", name, status)
		}
	}
	if f.exists(`SELECT 1 FROM paperboat.mcp_authorizations WHERE consent_id=$1 AND cardinality(write_toolsets)>0`, sid) {
		t.Fatal("a refused PATCH changed the grants")
	}
	// The console may grant only toolsets that have hosted write tools.
	for _, bad := range []string{`{"write_toolsets":["nope"]}`, `{"write_toolsets":["exec"]}`, `{"write_toolsets":"machines"}`, `{}`, `{"write_toolsets":[],"x":1}`} {
		if status, _ := f.api(http.MethodPatch, "/v1/mcp-clients/"+sid, bad, true, ""); status != http.StatusBadRequest {
			t.Errorf("PATCH %s = %d, want 400", bad, status)
		}
	}
	if status, _ := f.api(http.MethodPatch, "/v1/mcp-clients/not-a-consent", grant, true, ""); status != http.StatusNotFound {
		t.Errorf("PATCH of an unknown authorization = %d, want 404", status)
	}

	f.toolsets("machines")
	if isError, text = f.call(session, "machine_update", awake(true)); isError || f.availability() != "keep_awake" {
		t.Fatalf("write with its toolset on = %v %q (%q)", isError, text, f.availability())
	}
	// Another toolset is still off.
	if isError, text = f.call(session, "tunnel_update", map[string]any{"tunnel": "x", "state": "paused"}); !isError || !strings.Contains(text, `"tunnels"`) {
		t.Fatalf("a tool of another toolset = %v %q", isError, text)
	}
	// Activity says where people sign in from, so reading it is off until the person allows it too.
	if isError, text = f.call(session, "activity", map[string]any{}); !isError || !strings.Contains(text, `"account"`) {
		t.Fatalf("activity without its toolset = %v %q", isError, text)
	}
	// Turning it off applies to the next call.
	f.toolsets()
	if isError, text = f.call(session, "machine_update", awake(false)); !isError || f.availability() != "keep_awake" {
		t.Fatalf("write after the grant was removed = %v %q (%q)", isError, text, f.availability())
	}

	f.connect(f.mcpToken, "Paperboat") // the same authorization under another name: the first one stays
	// The list shows the agent with the name it gave; a CLI login and the console read it, an MCP token does not.
	for name, tc := range map[string]struct {
		cookies bool
		bearer  string
		want    int
	}{"console": {true, "", 200}, "CLI token": {false, f.cliToken, 200}, "MCP token": {false, f.mcpToken, 401}} {
		status, out := f.api(http.MethodGet, "/v1/mcp-clients", "", tc.cookies, tc.bearer)
		if status != tc.want {
			t.Fatalf("GET /v1/mcp-clients as %s = %d %v", name, status, out)
		}
		if tc.want == 200 {
			clients := out["data"].(map[string]any)["clients"].([]any)
			if len(clients) != 1 || clients[0].(map[string]any)["id"] != sid || clients[0].(map[string]any)["client_name"] != "Test Agent" {
				t.Fatalf("clients as %s = %v", name, clients)
			}
		}
	}

	// The activity shows each grant change and each call, the refused ones too, and never the arguments.
	changed := f.events("mcp.authorization.toolsets_changed")
	if len(changed) != 2 || changed[1].Details["toolsets"] == nil || changed[1].Actor.ID != f.user {
		t.Fatalf("grant changes = %+v", changed)
	}
	var outcomes []string
	for _, e := range f.events("mcp.tool.called") {
		outcomes = append(outcomes, fmt.Sprint(e.Details["tool"], ":", e.Details["outcome"], ":", e.Result, ":", e.Reason))
		if e.Details["client_name"] != "Test Agent" || e.Details["source"] != "hosted" || e.Details["authorization_id"] != sid || e.Area != "agents" {
			t.Errorf("tool call event = %+v", e)
		}
		if raw, _ := json.Marshal(e); strings.Contains(string(raw), "mcp-host") {
			t.Errorf("a tool call event carries arguments: %s", raw)
		}
	}
	want := []string{"machine_update:denied:denied:toolset_not_granted", "machine_update:ok:success:", "tunnel_update:denied:denied:toolset_not_granted", "activity:denied:denied:toolset_not_granted", "machine_update:denied:denied:toolset_not_granted"}
	if len(outcomes) != len(want) {
		t.Fatalf("tool call events = %v, want %v", outcomes, want)
	}
	for i := range want { // newest first
		if outcomes[len(want)-1-i] != want[i] {
			t.Fatalf("tool call events (oldest first) = %v, want %v", outcomes, want)
		}
	}
}

func (f *mcpFixture) exists(query string, args ...any) bool {
	f.t.Helper()
	var one int
	err := f.store.SQL().QueryRowContext(f.t.Context(), query, args...).Scan(&one)
	return err == nil
}

// A risky call returns a link instead of running; the person approves that exact call in the console; the same call then
// runs once. Other arguments, a used, denied, expired or too many approvals are not covered or refused.
func TestHostedMCPRiskyCallsNeedThePersonsApproval(t *testing.T) {
	f := newMCPFixture(t, func(cfg *config.Config) { cfg.MCP.MaxPendingApprovals = 2 })
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("machines")
	args := map[string]any{"machine": "mcp-host"}

	isError, text := f.call(session, "machine_revoke", args)
	if !isError || f.machineState() != "online" || !strings.Contains(text, "exactly the same arguments") {
		t.Fatalf("risky call without approval = %v %q (machine %s)", isError, text, f.machineState())
	}
	id := f.approvalID(text)
	if _, text2 := f.call(session, "machine_revoke", args); f.approvalID(text2) != id {
		t.Fatalf("the same call asked for a second approval: %q", text2)
	}

	// The person sees what they approve; the agent's credentials cannot approve, deny or read it.
	status, out := f.api(http.MethodGet, "/v1/mcp-approvals/"+id, "", true, "")
	approval, _ := out["data"].(map[string]any)["approval"].(map[string]any)
	if status != 200 || approval["tool"] != "machine_revoke" || approval["state"] != "pending" || approval["mcp_client_id"] != f.claims["sid"] || !strings.Contains(fmt.Sprint(approval["question"]), `Remove the machine "mcp-host" from`) ||
		approval["arguments"].(map[string]any)["machine"] != "mcp-host" {
		t.Fatalf("approval = %d %v", status, out)
	}
	for name, bearer := range map[string]string{"MCP token": f.mcpToken, "CLI token": f.cliToken, "nothing": ""} {
		for _, action := range []string{"approve", "deny"} {
			if status, _ := f.api(http.MethodPost, "/v1/mcp-approvals/"+id+"/"+action, "", false, bearer); status != http.StatusUnauthorized && status != http.StatusForbidden {
				t.Errorf("%s with %s = %d, want a refusal", action, name, status)
			}
		}
		if status, _ := f.api(http.MethodGet, "/v1/mcp-approvals/"+id, "", false, bearer); status != http.StatusUnauthorized && status != http.StatusForbidden {
			t.Errorf("GET approval with %s = %d, want a refusal", name, status)
		}
	}
	if isError, _ = f.call(session, "machine_revoke", args); !isError || f.machineState() != "online" {
		t.Fatal("a refused approval attempt let the call run")
	}
	// Another account cannot see or decide it.
	other := f.otherAccount()
	if status, _ := other.api(http.MethodPost, "/v1/mcp-approvals/"+id+"/approve", "", true, ""); status != http.StatusNotFound {
		t.Fatalf("another account's approve = %d, want 404", status)
	}

	if status, out = f.api(http.MethodPost, "/v1/mcp-approvals/"+id+"/approve", "", true, ""); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	// An agent that can open the link shows the same words in its own window, with the name of what it gave an ID for.
	shown := ""
	opener, err := mcp.NewClient(&mcp.Implementation{Name: "Test Agent", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}},
		ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			shown = r.Params.Message
			return &mcp.ElicitResult{Action: "decline"}, nil
		},
	}).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: f.server.URL + mcpPath, HTTPClient: &http.Client{Transport: bearerTransport{f.mcpToken}}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opener.Close()
	named := `Remove the machine "mcp-host" (` + f.machine + `) from`
	if _, text = f.call(opener, "machine_revoke", map[string]any{"machine": f.machine}); !strings.Contains(shown, named) {
		t.Fatalf("the agent's window shows %q (%s), want %q", shown, text, named)
	}
	if _, out = f.api(http.MethodGet, "/v1/mcp-approvals/"+f.approvalID(text), "", true, ""); !strings.Contains(fmt.Sprint(out["data"].(map[string]any)["approval"].(map[string]any)["question"]), named) {
		t.Fatalf("the console shows %v, want %q", out, named)
	}
	if status, _ = f.api(http.MethodPost, "/v1/mcp-approvals/"+id+"/approve", "", true, ""); status != http.StatusConflict {
		t.Fatalf("approving twice = %d, want 409", status)
	}
	// Other arguments are not covered: the id of the machine is another call than its name.
	if isError, text = f.call(session, "machine_revoke", map[string]any{"machine": f.machine}); !isError || f.approvalID(text) == id || f.machineState() != "online" {
		t.Fatalf("a call with other arguments ran or reused the approval: %v %q", isError, text)
	}
	// The approved call runs, once.
	if isError, text = f.call(session, "machine_revoke", args); isError || f.machineState() == "online" {
		t.Fatalf("approved call = %v %q (machine %s)", isError, text, f.machineState())
	}
	f.exec(`UPDATE user_machines SET state='online' WHERE id=$1`, f.machine)
	if isError, text = f.call(session, "machine_revoke", args); !isError || f.approvalID(text) == id || f.machineState() != "online" {
		t.Fatalf("reuse of a used approval = %v %q (machine %s)", isError, text, f.machineState())
	}

	// Two approvals are waiting now (the other arguments, and the reuse): the account is at its limit.
	if isError, text = f.call(session, "machine_revoke", map[string]any{"machine": "mcp-host", "workspace": "personal"}); !isError || !strings.Contains(text, "waiting for the person's approval") || strings.Contains(text, "approvals/") {
		t.Fatalf("call over the pending approvals limit = %v %q", isError, text)
	}

	// A denied call stays refused for the approval's lifetime, however often it is repeated.
	reuse := f.approvalID(func() string { _, t2 := f.call(session, "machine_revoke", args); return t2 }())
	if status, out = f.api(http.MethodPost, "/v1/mcp-approvals/"+reuse+"/deny", "", true, ""); status != 200 {
		t.Fatalf("deny = %d %v", status, out)
	}
	for range 2 {
		if isError, text = f.call(session, "machine_revoke", args); !isError || !strings.Contains(text, "denied") || strings.Contains(text, "approvals/") || f.machineState() != "online" {
			t.Fatalf("denied call = %v %q", isError, text)
		}
	}

	// An approval ends when its time is up, approved or not.
	f.exec(`UPDATE paperboat.mcp_approvals SET state='approved', expires_at=now()-interval '1 second' WHERE id=$1`, reuse)
	if isError, text = f.call(session, "machine_revoke", args); !isError || f.machineState() != "online" || f.approvalID(text) == reuse {
		t.Fatalf("expired approval = %v %q", isError, text)
	}
	if status, out = f.api(http.MethodGet, "/v1/mcp-approvals/"+reuse, "", true, ""); status != 200 || out["data"].(map[string]any)["approval"].(map[string]any)["state"] != "expired" {
		t.Fatalf("expired approval read = %d %v", status, out)
	}

	// Every step is in the activity, once, by name.
	for action, count := range map[string]int{"mcp.approval.requested": 4, "mcp.approval.approved": 1, "mcp.approval.denied": 1, "mcp.approval.used": 1, "mcp.approval.expired": 1} {
		if got := len(f.events(action)); got != count {
			t.Errorf("%s events = %d, want %d", action, got, count)
		}
	}
	for _, e := range f.activity() {
		if raw, _ := json.Marshal(e); strings.Contains(string(raw), "mcp-host") {
			t.Errorf("an agent event carries arguments: %s", raw)
		}
	}
}

// otherAccount is a second signed-in account on the same server.
func (f *mcpFixture) otherAccount() *mcpFixture {
	f.t.Helper()
	other := *f
	email := "other_" + f.suffix + "@example.test"
	other.cookies = loginCookies(f.t, f.handler, "other_subject_"+f.suffix+":"+email+":Other")
	other.user = userIDByEmail(f.t, f.store, email)
	return &other
}

// Disconnecting ends the authorization at once and revokes it at WorkOS, which revokes per user and client: the
// person's other authorizations of the same client end with it. Only the person (console or CLI) may do it, never the agent.
func TestHostedMCPDisconnectEndsTheAuthorization(t *testing.T) {
	f := newMCPFixture(t, nil)
	session := f.connect(f.mcpToken, "Test Agent")
	if isError, text := f.call(session, "machine_list", map[string]any{}); isError {
		t.Fatal(text)
	}
	sid := f.claims["sid"].(string)
	// A second authorization of the same client (the person signed in again on another device).
	second := f.issuer.Claims(f.subject, f.resource)
	second["sid"] = "app_consent_second_" + f.suffix
	secondToken := f.issuer.Token(t, second)
	f.connect(secondToken, "Test Agent")
	// And one of another client, which stays.
	third := f.issuer.Claims(f.subject, f.resource)
	third["sid"], third["client_id"] = "app_consent_third_"+f.suffix, "https://other.example.test/metadata.json"
	thirdToken := f.issuer.Token(t, third)
	f.connect(thirdToken, "Other Agent")

	if status, _ := f.api(http.MethodDelete, "/v1/mcp-clients/"+sid, "", false, f.mcpToken); status != http.StatusUnauthorized && status != http.StatusForbidden {
		t.Fatalf("the agent disconnecting itself with its MCP token = %d, want a refusal", status)
	}
	if len(f.revoker.calls) != 0 {
		t.Fatal("a refused disconnect reached WorkOS")
	}
	if status, _ := f.api(http.MethodDelete, "/v1/mcp-clients/nope", "", false, f.cliToken); status != http.StatusNotFound {
		t.Fatalf("disconnect of an unknown authorization = %d, want 404", status)
	}
	status, out := f.api(http.MethodDelete, "/v1/mcp-clients/"+sid, "", false, f.cliToken)
	if client, _ := out["data"].(map[string]any)["client"].(map[string]any); status != 200 || client["id"] != sid {
		t.Fatalf("disconnect with a CLI token = %d %v", status, out)
	}
	if want := []string{f.subject + " " + f.claims["client_id"].(string)}; fmt.Sprint(f.revoker.calls) != fmt.Sprint(want) {
		t.Fatalf("WorkOS revocations = %v, want %v", f.revoker.calls, want)
	}
	for name, token := range map[string]string{"the disconnected authorization": f.mcpToken, "the other of the same client": secondToken} {
		if rec := postMCPAs(f.server.Config.Handler, token); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s after disconnect = %d, want 401", name, rec.Code)
		}
	}
	if rec := postMCPAs(f.server.Config.Handler, thirdToken); rec.Code != http.StatusOK {
		t.Errorf("an authorization of another client = %d, want 200", rec.Code)
	}
	status, out = f.api(http.MethodGet, "/v1/mcp-clients", "", true, "")
	clients := out["data"].(map[string]any)["clients"].([]any)
	if status != 200 || len(clients) != 1 || clients[0].(map[string]any)["id"] != third["sid"] {
		t.Fatalf("clients after disconnect = %d %v", status, out)
	}
	if status, _ = f.api(http.MethodDelete, "/v1/mcp-clients/"+sid, "", true, ""); status != http.StatusNotFound {
		t.Fatalf("disconnecting twice = %d, want 404", status)
	}
	if got := len(f.events("mcp.authorization.disconnected")); got != 2 {
		t.Fatalf("disconnect events = %d, want 2 (the one asked for and the other of its client)", got)
	}
}

func postMCPAs(handler http.Handler, token string) *httptest.ResponseRecorder {
	return postMCP(handler, token, mcpListToolsBody)
}

// Concurrent hosted calls are bounded per account, and the refusal is a tool error that is audited.
func TestHostedMCPInFlightCap(t *testing.T) {
	f := newMCPFixture(t, func(cfg *config.Config) { cfg.MCP.MaxInFlightCalls = 1 })
	session := f.connect(f.mcpToken, "Test Agent")
	calls := &mcpCalls{maxInFlight: 1, inFlight: map[string]int{}}
	if !calls.acquire(f.user) || calls.acquire(f.user) || !calls.acquire("someone-else") {
		t.Fatal("the cap is one call per account")
	}
	calls.release(f.user)
	if !calls.acquire(f.user) {
		t.Fatal("a finished call frees its place")
	}
	if isError, text := f.call(session, "machine_list", map[string]any{}); isError {
		t.Fatalf("a call within the cap = %q", text)
	}
	// Over the cap through the endpoint: a real handler blocked on a held call is not needed, the cap of zero refuses.
	closed := newMCPFixture(t, func(cfg *config.Config) { cfg.MCP.MaxInFlightCalls = 0 })
	s := closed.connect(closed.mcpToken, "Test Agent")
	if isError, text := closed.call(s, "machine_list", map[string]any{}); !isError || !strings.Contains(text, "Too many tool calls") {
		t.Fatalf("a call over the cap = %v %q", isError, text)
	}
	if events := closed.events("mcp.tool.called"); len(events) != 1 || events[0].Result != "denied" || events[0].Reason != "too_many_calls" {
		t.Fatalf("the refused call is audited as %+v", events)
	}
}

// pb mcp reports each call it ran locally; it shows in the same activity.
func TestLocalMCPToolCallsAreReported(t *testing.T) {
	f := newMCPFixture(t, nil)
	post := func(body, bearer string) int {
		status, _ := f.api(http.MethodPost, "/v1/mcp-tool-calls", body, false, bearer)
		return status
	}
	if status := post(`{"tool":"exec","client_name":"Claude Desktop","outcome":"denied","duration_ms":12}`, f.cliToken); status != http.StatusNoContent {
		t.Fatalf("report = %d, want 204", status)
	}
	// pb signed in with a token for one machine reports too, and says which terminal the call was about.
	_, scoped := f.apiToken("one-machine", workspace.Scope{ID: "personal"}, `[{"dst":["machine:mcp-host"],"allow":["terminal"]}]`)
	if status := post(`{"tool":"session_type","outcome":"ok","duration_ms":1,"machine_id":"`+f.machine+`","terminal_session_id":"terminal_1"}`, scoped); status != http.StatusNoContent {
		t.Fatalf("report with a scoped token = %d, want 204", status)
	}
	if typed := f.events("mcp.tool.called")[0]; typed.Details["machine_id"] != f.machine || typed.Details["terminal_session_id"] != "terminal_1" {
		t.Fatalf("the report lacks the terminal: %+v", typed)
	}
	if status := post(`{"tool":"machine_list","outcome":"ok","duration_ms":0}`, f.cliToken); status != http.StatusNoContent {
		t.Fatalf("report = %d, want 204", status)
	}
	for name, body := range map[string]string{"not a tool name": `{"tool":"rm -rf /","outcome":"ok","duration_ms":1}`, "bad outcome": `{"tool":"exec","outcome":"fine","duration_ms":1}`,
		"text as an ID":     `{"tool":"exec","outcome":"ok","duration_ms":1,"terminal_session_id":"rm -rf /"}`,
		"negative duration": `{"tool":"exec","outcome":"ok","duration_ms":-1}`, "no duration": `{"tool":"exec","outcome":"ok"}`,
		"extra field": `{"tool":"exec","outcome":"ok","duration_ms":1,"arguments":{"command":"secret"}}`, "long name": `{"tool":"exec","outcome":"ok","duration_ms":1,"client_name":"` + strings.Repeat("a", 129) + `"}`} {
		if status := post(body, f.cliToken); status != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, status)
		}
	}
	if status := post(`{"tool":"exec","outcome":"ok","duration_ms":1}`, f.mcpToken); status != http.StatusUnauthorized {
		t.Errorf("report with an MCP token = %d, want 401", status)
	}
	if status := post(`{"tool":"exec","outcome":"ok","duration_ms":1}`, ""); status != http.StatusUnauthorized {
		t.Errorf("report without sign-in = %d, want 401", status)
	}
	events := f.events("mcp.tool.called")
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	denied := events[2]
	if denied.Details["tool"] != "exec" || denied.Details["source"] != "local" || denied.Details["client_name"] != "Claude Desktop" || denied.Result != "denied" || denied.Details["duration_ms"] == nil {
		t.Fatalf("local call event = %+v", denied)
	}
	// Rate limited per account.
	limited := newMCPFixture(t, func(cfg *config.Config) { cfg.RateLimits.MCPCallsPerMinute, cfg.RateLimits.MCPCallsBurst = 1, 1 })
	first, _ := limited.api(http.MethodPost, "/v1/mcp-tool-calls", `{"tool":"exec","outcome":"ok","duration_ms":1}`, false, limited.cliToken)
	second, _ := limited.api(http.MethodPost, "/v1/mcp-tool-calls", `{"tool":"exec","outcome":"ok","duration_ms":1}`, false, limited.cliToken)
	if first != http.StatusNoContent || second != http.StatusTooManyRequests {
		t.Fatalf("rate limit = %d then %d, want 204 then 429", first, second)
	}
}

// The area filter of the activity API lists the agent events, and only the person's own.
func TestAgentEventsAreFiledUnderTheAgentsArea(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.connect(f.mcpToken, "Test Agent")
	for _, e := range f.activity() {
		if e.Area != "agents" || e.Workspace != "personal:"+f.user {
			t.Errorf("event %s is filed under %s in %s", e.Action, e.Area, e.Workspace)
		}
	}
	if len(f.events("mcp.authorization.connected")) != 1 {
		t.Fatal("the connect event is not in the agents area")
	}
	other := f.otherAccount()
	if events := other.activity(); len(events) != 0 {
		t.Fatalf("another account sees %d agent events", len(events))
	}
}
