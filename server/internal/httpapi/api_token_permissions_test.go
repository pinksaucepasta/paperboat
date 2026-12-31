package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The areas and their routes are the documented ones: each exists, each id in it is checked, and no route is in two.
func TestTokenAreasNameRealRoutes(t *testing.T) {
	registered := map[string]bool{}
	for _, route := range registeredRoutes(routerSource(t)) {
		registered[pathParameter.ReplaceAllString(route, "{}")] = true
	}
	// Ids the route itself looks up in the team, policy or ENV scope that another part of its path names.
	inside := []string{"approval_id", "record_id", "invitation_id", "machine", "kind", "owner_kind", "owner_id"}
	if len(tokenAreas) != len(auth.TokenAreas) {
		t.Errorf("%d areas have routes, want %d", len(tokenAreas), len(auth.TokenAreas))
	}
	seen := map[string]bool{}
	for area, routes := range tokenAreas {
		if !slices.Contains(auth.TokenAreas, area) {
			t.Errorf("%s is no permission", area)
		}
		for _, route := range slices.Concat(routes.Read, routes.Change) {
			if !registered[pathParameter.ReplaceAllString(route, "{}")] {
				t.Errorf("%s: the router has no %s", area, route)
			}
			if seen[route] {
				t.Errorf("%s is listed twice", route)
			}
			seen[route] = true
			for _, m := range pathParameter.FindAllStringSubmatch(route, -1) {
				if pathKind[m[1]] == "" && !slices.Contains(scopedPathHarmless, m[1]) && !slices.Contains(inside, m[1]) {
					t.Errorf("%s: nothing checks {%s}", route, m[1])
				}
			}
		}
		for _, route := range routes.Read {
			if !strings.HasPrefix(route, "GET ") && !strings.HasSuffix(route, "/policy/validate") && !strings.HasSuffix(route, "/policy/explain") {
				t.Errorf("%s: %s is no reading", area, route)
			}
		}
	}
}

// What the router accepts for buying, sign-in settings and making a team is closed to every token, also one that may do
// everything else.
func TestNoTokenBuysOrChangesSignIn(t *testing.T) {
	closed := 0
	everything := auth.TokenPermissions{}
	for _, area := range auth.TokenAreas {
		everything[area] = auth.TokenChange
	}
	for _, route := range registeredRoutes(routerSource(t)) {
		method, path, _ := strings.Cut(route, " ")
		if strings.HasPrefix(path, "/v1/setup-link/") {
			continue // reads the link's own cookie, never a token
		}
		if method == http.MethodGet || route != "POST /v1/teams" && !strings.HasPrefix(path, "/v1/billing/") && !strings.Contains(path, "/identity/") {
			continue
		}
		closed++
		for _, limited := range []bool{false, true} {
			w := httptest.NewRecorder()
			if _, ok := tokenMayCall(w, httptest.NewRequest(method, pathParameter.ReplaceAllString(path, "x_1"), nil), limited, everything); ok || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "browser_session_required") {
				t.Errorf("%s (limited %v) = %v %d %s", route, limited, ok, w.Code, w.Body)
			}
		}
	}
	if closed < 12 {
		t.Fatalf("%d routes found; this test no longer reads the router", closed)
	}
}

// A limited token, and a pb session made from it, does what its permissions name and its person may do at that moment.
func TestTokenPermissionsPostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t, func(store *db.DB, o *Options) {
		o.Activity = activity.New(store, o.Config.Business)
		o.EnvironmentVariables = environment.NewService(store, "http://127.0.0.1:8080")
		o.Tunnels, o.TunnelAPI = struct{ tunnelv1.API }{}, struct{ TunnelAPI }{}
	})
	team, other := f.teams[0], f.teams[1]
	scope := workspace.Scope{ID: team, TeamID: team}
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, "boss_"+f.user)
	made := 0
	issue := func(permissions string) map[string]string {
		t.Helper()
		made++
		_, secret, err := f.tokens.Create(t.Context(), f.user, scope, apitokens.CreateInput{Name: fmt.Sprintf("limited-%d", made), Permissions: []byte(permissions)}, "")
		if err != nil {
			t.Fatal(err)
		}
		return map[string]string{"token": secret, "pb session": f.session(t, secret)}
	}
	const outside, never, elsewhere = "outside_token_scope", "browser_session_required", "workspace_unavailable"
	type call struct {
		method, path, body string
		status             int // 0: anything but a refusal of the token
		code               string
	}
	check := func(bearers map[string]string, calls ...call) {
		t.Helper()
		for name, bearer := range bearers {
			for _, c := range calls {
				status, code, body := f.do(t, c.method, c.path, bearer, c.body)
				if c.status != 0 && (status != c.status || code != c.code) || c.status == 0 && slices.Contains([]string{outside, never, elsewhere}, code) {
					t.Errorf("%s: %s %s %s = %d %s, want %d %s", name, c.method, c.path, c.body, status, body, c.status, c.code)
				}
			}
		}
	}
	policy, action := "/v1/workspaces/"+team+"/policy", "/v1/teams/"+team+"/actions"
	check(issue(`{"machines":"read","logs":"read","members":"change"}`),
		call{"GET", "/v1/machines?workspace=" + team, "", 200, ""}, call{"GET", "/v1/activity?workspace=" + team, "", 200, ""},
		call{"GET", "/v1/teams/" + team + "/members", "", 200, ""},
		call{"PATCH", "/v1/machines/mch_1", `{}`, 403, outside}, call{"GET", policy, "", 403, outside}, call{"PUT", policy, `{}`, 403, outside},
		call{"GET", "/v1/environment/scopes", "", 403, outside}, call{"GET", "/v1/workspaces/" + team + "/recipes", "", 403, outside},
		call{"POST", action, `{"action":"remove","account_id":"nobody"}`, 0, ""},
		call{"POST", action, `{"operation_id":"op","expected_generation":1,"action":"rename","name":"x"}`, 403, outside}, call{"POST", action, `{"action":"private_access"}`, 403, outside},
		call{"POST", action, `{"action":"delete"}`, 403, never}, call{"POST", action, `{"action":"transfer"}`, 403, never}, call{"POST", action, `{"action":"leave"}`, 403, never},
		call{"GET", "/v1/teams/" + other + "/members", "", 403, elsewhere}, call{"GET", "/v1/activity?workspace=" + other, "", 403, elsewhere})
	// Areas give no machine actions, and a full token no more than that.
	for name, bearer := range issue(`{"machines":"change"}`) {
		if status, _, body := f.do(t, "POST", "/v1/machines/mch_1/exec-descriptor", bearer, `{"schema":"paperboat.exec-descriptor-request/v1","operation_id":"op"}`); status < 400 {
			t.Errorf("%s runs commands without a machine action: %d %s", name, status, body)
		}
	}
	check(f.credentials(t, scope), call{"POST", action, `{"action":"delete"}`, 403, never}, call{"POST", action, `{"action":"transfer"}`, 403, never}, call{"GET", policy, "", 200, ""})
	// Who can open a tunnel changes only with Tunnels: Change.
	check(issue(`{"tunnels":"read","machines":"change"}`), call{"PATCH", "/v1/tunnels/tun_1?workspace=" + team, `{"access_mode":"public"}`, 403, outside})
	// An env token of the team writes neither its person's own ENV nor another team's.
	check(issue(`{"env":"change"}`), call{"PUT", "/v1/environment/scopes/personal/" + f.user, `{}`, 403, elsewhere},
		call{"PUT", "/v1/environment/scopes/team/" + other, `{}`, 403, elsewhere}, call{"PUT", "/v1/environment/layers/mch_elsewhere", `{}`, 403, elsewhere},
		call{"GET", "/v1/environment/layers/mch_elsewhere", "", 403, elsewhere})
	// A recipe outlives the token, so its permission revokes one and changes none.
	check(issue(`{"recipes":"change"}`), call{"PUT", "/v1/workspaces/" + team + "/recipes/ci", `{}`, 403, outside}, call{"POST", "/v1/workspaces/" + team + "/recipes/ci/revoke", `{}`, 0, ""})
	// The person's own rights decide on every request: once a member, their token reads no policy either.
	reads := issue(`{"access_policy":"change"}`)
	check(reads, call{"GET", policy, "", 200, ""}, call{"POST", action, `{"operation_id":"op","expected_generation":1,"action":"rename","name":"x"}`, 403, outside})
	f.exec(t, `UPDATE teams SET owner_account=$2 WHERE team_id=$1`, team, "boss_"+f.user)
	for name, bearer := range reads {
		if status, code, body := f.do(t, "GET", policy, bearer, ""); status != http.StatusForbidden || code == outside {
			t.Errorf("%s: a member's token reads the policy: %d %s", name, status, body)
		}
	}
}

func TestTokenPermissionsAreCheckedAtCreationPostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	for _, bad := range []string{`{}`, `{"billing":"read"}`, `{"logs":"change"}`, `[]`} {
		_, _, err := f.tokens.Create(t.Context(), f.user, workspace.Scope{ID: "personal"}, apitokens.CreateInput{Name: "bad", Permissions: []byte(bad)}, "")
		if err == nil || !strings.HasPrefix(err.Error(), "The token permissions are not valid: ") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	token, _, err := f.tokens.Create(t.Context(), f.user, workspace.Scope{ID: "personal"}, apitokens.CreateInput{Name: "good", Permissions: []byte(`{"env":"read"}`)}, "")
	if err != nil || token.Permissions["env"] != auth.TokenRead || token.Scope != nil {
		t.Errorf("token = %+v, %v", token, err)
	}
}
