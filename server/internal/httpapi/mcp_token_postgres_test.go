package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func (f *mcpFixture) apiToken(name string, ws workspace.Scope, scope string) (apitokens.Token, string) {
	f.t.Helper()
	in := apitokens.CreateInput{Name: name}
	if scope != "" {
		in.Scope = json.RawMessage(scope)
	}
	token, secret, err := f.tokens.Create(f.t.Context(), f.user, ws, in, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return token, secret
}

// An agent without a browser uses an API token on /v1/mcp: it reaches what the token reaches on the API, and no more.
func TestHostedMCPWithAnAPIToken(t *testing.T) {
	f := newMCPFixture(t, nil)
	personal := workspace.Scope{ID: "personal"}
	token, secret := f.apiToken("ci", personal, "")
	session := f.connect(secret, "CI Agent")

	if isError, text := f.call(session, "machine_list", nil); isError || !strings.Contains(text, "mcp-host") {
		t.Fatalf("machine_list = %v %q", isError, text)
	}
	if isError, text := f.call(session, "overview", nil); isError || !strings.Contains(text, "API token ci") {
		t.Fatalf("overview = %v %q", isError, text)
	}
	// As on the API, no console switch is involved: the token itself is the permission.
	if isError, text := f.call(session, "machine_update", map[string]any{"machine": "mcp-host", "keep_awake": true}); isError {
		t.Fatalf("a change the token may make = %q", text)
	}
	for tool, args := range map[string]map[string]any{"machine_revoke": {"machine": "mcp-host"}, "machine_update": {"machine": "mcp-host", "name": "renamed"}} {
		if isError, text := f.call(session, tool, args); !isError || !strings.Contains(text, "needs the person's approval") || !strings.Contains(text, "API token cannot ask") {
			t.Errorf("%s = %v %q, want a refusal that says why", tool, isError, text)
		}
	}
	var alias, state string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT alias,state FROM user_machines WHERE id=$1`, f.machine).Scan(&alias, &state); err != nil || alias != "mcp-host" || state != "online" {
		t.Fatalf("a refused call changed the machine: %q %q %v", alias, state, err)
	}
	var named, denied bool
	for _, event := range f.events("agent.tool_called") {
		if event.Actor.TokenID != token.ID || event.Details["api_token"] != "ci" {
			t.Fatalf("activity does not name the token: %+v", event)
		}
		named = named || event.Details["client_name"] == "CI Agent"
		denied = denied || event.Reason == "approval_needs_sign_in"
	}
	if !named || !denied {
		t.Fatalf("activity lacks the agent's name (%v) or the refusal (%v)", named, denied)
	}

	// Revoking ends the agent that is already connected.
	if _, err := f.tokens.Revoke(t.Context(), f.user, personal, token.ID); err != nil {
		t.Fatal(err)
	}
	if rec := postMCPAs(f.server.Config.Handler, secret); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "api_token_invalid") {
		t.Fatalf("a revoked token = %d %s", rec.Code, rec.Body.String())
	}
	// Also in the middle of a call: each request a tool makes is checked again.
	reached := mcpTokenRoutes(Options{Config: f.cfg, APITokens: f.tokens}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a revoked token reached a route") }))
	req := httptest.NewRequest(http.MethodGet, "/v1/machines", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	if reached.ServeHTTP(rec, req); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a revoked token inside a call = %d", rec.Code)
	}

	expiring, secret := f.apiToken("old", personal, "")
	if rec := postMCPAs(f.server.Config.Handler, secret); rec.Code != http.StatusOK {
		t.Fatalf("a live token = %d %s", rec.Code, rec.Body.String())
	}
	f.exec(`UPDATE api_tokens SET created_at=now()-interval '2 days', expires_at=now()-interval '1 second' WHERE id=$1`, expiring.ID)
	if rec := postMCPAs(f.server.Config.Handler, secret); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an expired token = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHostedMCPKeepsAnAPITokenToItsScopeAndWorkspace(t *testing.T) {
	f := newMCPFixture(t, nil)
	other := "mcp_other_" + f.suffix
	f.exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, other, f.user)
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'another-host','linux','amd64','/workspace','online','occupied',true,1)`, other, f.user)
	_, narrow := f.apiToken("narrow", workspace.Scope{ID: "personal"}, `[{"dst":["machine:another-host"],"allow":["exec"]}]`)
	session := f.connect(narrow, "CI Agent")
	if isError, text := f.call(session, "machine_list", nil); isError || strings.Contains(text, "mcp-host") {
		t.Fatalf("a token for another machine lists this one: %v %q", isError, text)
	}
	for tool, args := range map[string]map[string]any{
		"machine_get":    {"machines": []string{f.machine}},
		"machine_update": {"machine": f.machine, "keep_awake": true},
		"activity":       {},
	} {
		if isError, text := f.call(session, tool, args); !isError || strings.Contains(text, "mcp-host") {
			t.Errorf("%s outside the token's scope = %v %q", tool, isError, text)
		}
	}
	if mode := f.availability(); mode != "" {
		t.Fatalf("the narrow token changed the machine to %q", mode)
	}

	team := "mcp-team-" + f.suffix
	f.exec(`INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.user)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, f.user)
	_, secret := f.apiToken("team", workspace.Scope{ID: team, TeamID: team}, "")
	session = f.connect(secret, "CI Agent")
	if isError, text := f.call(session, "machine_list", nil); strings.Contains(text, "mcp-host") {
		t.Fatalf("a team's token lists a personal machine: %v %q", isError, text)
	}
	if isError, text := f.call(session, "machine_list", map[string]any{"workspace": "personal"}); !isError || !strings.Contains(text, "workspace_unavailable") {
		t.Fatalf("a team's token in the personal workspace = %v %q", isError, text)
	}
}
