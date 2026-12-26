package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func tool(t *testing.T, name string) Tool {
	t.Helper()
	for _, tool := range Shared() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("no tool %s", name)
	return Tool{}
}

// fakeAPI answers "METHOD path" (path without /v1) and keeps every request it got.
type fakeAPI struct {
	answers map[string]func(Request) (any, error)
	got     []Request
}

func (f *fakeAPI) call(_ context.Context, _ string, r Request) (Answer, error) {
	f.got = append(f.got, r)
	answer := f.answers[r.Method+" "+strings.TrimPrefix(r.Path, "/v1")]
	if answer == nil {
		return Answer{}, &Error{Status: 404, Code: "not_found", Message: "no " + r.Method + " " + r.Path}
	}
	value, err := answer(r)
	if err != nil {
		return Answer{}, err
	}
	raw, err := json.Marshal(value)
	return Answer{ETag: `"v1"`, Data: raw}, err
}

func (f *fakeAPI) writes() []string {
	var out []string
	for _, r := range f.got {
		if r.Method != http.MethodGet {
			body, _ := json.Marshal(r.Body)
			out = append(out, r.Method+" "+strings.TrimPrefix(r.Path, "/v1")+" "+string(body))
		}
	}
	return out
}

func always(value any) func(Request) (any, error) {
	return func(Request) (any, error) { return value, nil }
}

func run(t *testing.T, f *fakeAPI, name, arguments string) (string, error) {
	t.Helper()
	tool := tool(t, name)
	args, err := tool.Arguments(json.RawMessage(arguments))
	if err != nil {
		return "", err
	}
	return tool.Run(t.Context(), &Caller{API: f.call, Workspace: "personal"}, args)
}

// Every tool is complete and small enough that the whole list does not crowd an agent's context.
func TestEveryToolIsWellFormed(t *testing.T) {
	reads := []string{"", accountScope}
	seen, total := map[string]bool{}, 0
	for _, tool := range Shared() {
		listed, err := json.Marshal(tool.MCP())
		if err != nil {
			t.Fatal(err)
		}
		total += len(listed)
		if seen[tool.Name] || !regexp.MustCompile(`^[a-z]+(_[a-z]+)*$`).MatchString(tool.Name) || tool.Title == "" || tool.Toolset == "" {
			t.Errorf("%s: repeated, badly named or incomplete", tool.Name)
		}
		seen[tool.Name] = true
		if len(tool.Description) > 260 {
			t.Errorf("%s: a %d character description", tool.Name, len(tool.Description))
		}
		if strings.Contains(string(listed), `"null"`) {
			t.Errorf("%s: an input may be null: %s", tool.Name, listed)
		}
		for _, hint := range []string{`"destructiveHint":`, `"openWorldHint":`} {
			if !strings.Contains(string(listed), hint) {
				t.Errorf("%s leaves out %s, which clients read as true", tool.Name, hint)
			}
		}
		// Only these work on no single workspace, or name the team themselves.
		if !slices.Contains([]string{"team_get", "team_invite"}, tool.Name) && !strings.Contains(string(listed), `"workspace":{`) {
			t.Errorf("%s takes no workspace: a team's records are out of reach", tool.Name)
		}
		if tool.ReadOnly() != slices.Contains(reads, tool.Scope) {
			t.Errorf("%s: kind %d does not fit scope %q", tool.Name, tool.Kind, tool.Scope)
		}
	}
	if total > 24<<10 {
		t.Errorf("the tool list takes %d bytes of every agent's context", total)
	}
	t.Logf("%d tools, %d bytes", len(seen), total)
}

// A call that lets more people in, or loses something for good, is never run without the person's approval.
func TestCallsThatNeedApproval(t *testing.T) {
	for _, c := range []struct {
		tool, arguments string
		asks            bool
	}{
		{"machine_update", `{"machine":"a","keep_awake":true}`, false},
		{"machine_update", `{"machine":"a","offer_exit_node":false}`, false},
		{"machine_update", `{"machine":"a","offer_exit_node":true}`, true},
		{"machine_update", `{"machine":"a","name":"b"}`, true},
		{"machine_revoke", `{"machine":"a"}`, true},
		{"session_close", `{"machine":"a","session":"s"}`, true},
		{"tunnel_create", `{"machine":"a","name":"n","target":"80"}`, false},
		{"tunnel_create", `{"machine":"a","name":"n","target":"80","access":"private"}`, false},
		{"tunnel_create", `{"machine":"a","name":"n","target":"80","access":"team"}`, true},
		{"tunnel_create", `{"machine":"a","name":"n","target":"80","access":"public"}`, true},
		{"tunnel_update", `{"tunnel":"a","state":"paused"}`, false},
		{"tunnel_update", `{"tunnel":"a","state":"active"}`, true},
		{"tunnel_update", `{"tunnel":"a","expires_in":"24h"}`, true},
		{"tunnel_update", `{"tunnel":"a","name":"b"}`, true},
		{"tunnel_delete", `{"tunnel":"a"}`, true},
		{"access_set", `{"link":"a","access":"private"}`, false},
		{"access_set", `{"link":"a","remove_people":["a@example.test"]}`, false},
		{"access_set", `{"link":"a","access":"team"}`, true},
		{"access_set", `{"link":"a","access":"public"}`, true},
		{"access_set", `{"link":"a","access":"private","add_people":["a@example.test"]}`, true},
		{"access_key_delete", `{"link":"a","key":"hook"}`, true},
		{"service_publish", `{"machine":"a","target":"80","name":"n"}`, true},
		{"team_invite", `{"team":"t","email":"a@example.test"}`, true},
	} {
		tool := tool(t, c.tool)
		args, err := tool.Arguments(json.RawMessage(c.arguments))
		if err != nil {
			t.Fatalf("%s %s: %v", c.tool, c.arguments, err)
		}
		f := &fakeAPI{}
		if why := tool.Ask(t.Context(), &Caller{API: f.call, Workspace: "personal"}, args); (why != "") != c.asks {
			t.Errorf("%s %s asks %q, want asking %v", c.tool, c.arguments, why, c.asks)
		}
		if !c.asks && len(f.got) > 0 {
			t.Errorf("%s %s looked up names without asking", c.tool, c.arguments)
		}
	}
}

// The person approves what is written, not a look-alike of it.
func TestQuestionsShowWhatIsStored(t *testing.T) {
	for _, c := range []struct{ tool, arguments, shows string }{
		{"machine_update", `{"machine":"a","name":"p\u0430yroll"}`, `to "` + machinename.Sanitize("p\u0430yroll") + `".`},
		{"access_set", `{"link":"a","add_people":["*@\u0435xample.test"]}`, "*@xn--"},
	} {
		tool := tool(t, c.tool)
		args, err := tool.Arguments(json.RawMessage(c.arguments))
		if err != nil {
			t.Fatal(err)
		}
		if why := tool.Ask(t.Context(), &Caller{API: (&fakeAPI{}).call, Workspace: "personal"}, args); !strings.Contains(why, c.shows) {
			t.Errorf("%s asks %q, want %q in it", c.tool, why, c.shows)
		}
	}
	twins := []row{{"id": "s1", "name": "main"}, {"id": "s2", "name": "Main"}, {"id": "main", "name": "x"}}
	if got, err := openSession(twins, "main"); err != nil || got["id"] != "main" {
		t.Errorf("an ID loses to a name: %v %v", got, err)
	}
	if got, err := openSession(twins[:2], "main"); err == nil {
		t.Errorf("one of two sessions with the same name was chosen: %v", got)
	}
}

func TestArgumentsAreChecked(t *testing.T) {
	for arguments, ok := range map[string]bool{
		`{}`: true, `null`: true, ``: true, `{"state":["online","offline"],"limit":null}`: true,
		`{"state":["asleep"]}`: false, `{"state":"online"}`: false, `{"machine":"x"}`: false, `[]`: false,
	} {
		if _, err := tool(t, "machine_list").Arguments(json.RawMessage(arguments)); (err == nil) != ok {
			t.Errorf("machine_list %s: %v", arguments, err)
		}
	}
	a, _ := tool(t, "tunnel_create").Arguments(json.RawMessage(`{"name":"n","machine":"m","target":"80"}`))
	b, _ := tool(t, "tunnel_create").Arguments(json.RawMessage(` {"target":"80", "machine":"m","name":"n","access":null}`))
	if string(a) != string(b) {
		t.Errorf("equal calls have different bytes, so an approval would not match: %s %s", a, b)
	}
}

// One call covers several states, tags and platforms: the API is asked per combination and the answers are joined.
func TestListJoinsSeveralFilterValues(t *testing.T) {
	f := &fakeAPI{answers: map[string]func(Request) (any, error){"GET /machines": func(r Request) (any, error) {
		state, tag := r.Query.Get("state"), r.Query.Get("tag")
		items := []row{{"id": "m-both", "alias": "both", "online": state == "online"}, {"id": "m-" + state + tag, "alias": state + tag}}
		return row{"items": items}, nil
	}}}
	out, err := run(t, f, "machine_list", `{"state":["online","offline"],"tags":["ci","db"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 4 || strings.Count(out, `"id":"m-both"`) != 1 || strings.Count(out, `"id"`) != 5 {
		t.Errorf("%d requests, answer %s", len(f.got), out)
	}
}

func TestListPages(t *testing.T) {
	f := &fakeAPI{answers: map[string]func(Request) (any, error){"GET /tunnels": func(r Request) (any, error) {
		if r.Query.Get("cursor") == "" {
			return row{"items": []row{{"id": "t1", "name": "a"}, {"id": "t2", "name": "b"}}, "next_cursor": "c"}, nil
		}
		return row{"items": []row{{"id": "t3", "name": "c"}}}, nil
	}}}
	first, err := run(t, f, "tunnel_list", `{"limit":2}`)
	if err != nil || !strings.Contains(first, `"next_offset":2`) || strings.Contains(first, "t3") {
		t.Fatalf("first page %s %v", first, err)
	}
	second, err := run(t, f, "tunnel_list", `{"limit":2,"offset":2}`)
	if err != nil || strings.Contains(second, "next_offset") || !strings.Contains(second, "t3") || strings.Contains(second, "t2") {
		t.Fatalf("second page %s %v", second, err)
	}
}

func TestRenderBoundsAndCleans(t *testing.T) {
	var page Page
	for i := range 2000 {
		page.Items = append(page.Items, row{"id": fmt.Sprintf("machine-%04d", i), "note": "x\u202ey\u200b\U000E0041z"})
	}
	text, err := Render(page)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Items      []row `json:"items"`
		NextOffset int   `json:"next_offset"`
	}
	if err := json.Unmarshal([]byte(text), &back); err != nil || len(text) > maxPageBytes || back.NextOffset != len(back.Items) || len(back.Items) == 0 {
		t.Fatalf("%d bytes, %d items, next %d: %v", len(text), len(back.Items), back.NextOffset, err)
	}
	if back.Items[0]["note"] != "xyz" {
		t.Errorf("hidden characters kept: %q", back.Items[0]["note"])
	}
	long, _ := Render(strings.Repeat("é", maxTextBytes))
	if len(long) > maxTextBytes+64 || !strings.Contains(long, "more bytes]") {
		t.Errorf("a long text is not cut: %d", len(long))
	}
}

// What the API sends and an agent must not see stays out: recipe tokens and source, and anything that looks like a token.
func TestNoSecretsInAnswers(t *testing.T) {
	secret := "pbr_" + strings.Repeat("a1B2", 10)
	f := &fakeAPI{answers: map[string]func(Request) (any, error){
		"GET /workspaces/personal/recipes": always(row{"recipes": []row{{"name": "ci", "token": secret, "source": "x " + secret, "public_key": "k", "recipe": row{"tags": []string{"ci"}}}}}),
		"GET /machines":                    always(row{"items": []row{{"id": "m", "alias": "prints " + secret, "public_identity_key": "k"}}}),
	}}
	for _, name := range []string{"recipe_list", "machine_list"} {
		out, err := run(t, f, name, `{}`)
		if err != nil || strings.Contains(out, secret) || strings.Contains(out, "public") {
			t.Errorf("%s: %s %v", name, out, err)
		}
	}
}

// Creating takes the choices pb and the console have; a hosted agent's go to the machine as they are.
func TestTunnelCreateOffersEveryKind(t *testing.T) {
	for arguments, want := range map[string]string{
		`{"machine":"studio","name":"shop","target":"3000","subdomain":"my-shop","access":"team"}`: `{"access_mode":"team","name":"shop","origin":{"address":"127.0.0.1:3000","scheme":"http"},"subdomain":"my-shop","workspace":"personal"}`,
		`{"machine":"studio","name":"db","target":"tcp://127.0.0.1:5432"}`:                         `{"access_mode":"private","name":"db","origin":{"address":"127.0.0.1:5432","scheme":"tcp"},"workspace":"personal"}`,
		`{"machine":"studio","name":"game","target":"udp://127.0.0.1:19132","access":"public"}`:    `{"access_mode":"public","name":"game","origin":{"address":"127.0.0.1:19132","scheme":"udp"},"workspace":"personal"}`,
	} {
		f := &fakeAPI{answers: map[string]func(Request) (any, error){
			"GET /machines":                    always(row{"items": []row{{"id": "machine_1", "alias": "studio"}}}),
			"POST /machines/machine_1/tunnels": always(row{"id": "tunnel_1", "name": "n", "desired_state": "active"}),
		}}
		if _, err := run(t, f, "tunnel_create", arguments); err != nil || len(f.writes()) != 1 || f.writes()[0] != "POST /machines/machine_1/tunnels "+want {
			t.Errorf("%s: %v, wrote %v", arguments, err, f.writes())
		}
	}
}

// A temporary tunnel is stopped without a question, also when its machine reported on it meanwhile; a lasting one is
// asked about and deleted once.
func TestTunnelDeleteKnowsATemporaryOne(t *testing.T) {
	temporary := row{"id": "tunnel_1", "name": "calm-sea", "etag": `"1"`, "lease": row{"state": "ready"}}
	lasting := row{"id": "tunnel_2", "name": "web", "etag": `"1"`}
	conflict := func(Request) (any, error) { return nil, &Error{Status: 409, Code: "generation_conflict"} }
	f := &fakeAPI{answers: map[string]func(Request) (any, error){
		"GET /tunnels":          always(row{"items": []row{temporary, lasting}}),
		"GET /tunnels/tunnel_1": always(row{"id": "tunnel_1", "name": "calm-sea", "etag": `"2"`, "lease": row{"state": "ready"}}),
		"DELETE /tunnels/tunnel_1": func(r Request) (any, error) {
			if r.IfMatch != `"2"` {
				return conflict(r)
			}
			return row{}, nil
		},
		"DELETE /tunnels/tunnel_2": conflict,
	}}
	ask := func(name string) string {
		args, err := tool(t, "tunnel_delete").Arguments(json.RawMessage(`{"tunnel":"` + name + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		return tool(t, "tunnel_delete").Ask(t.Context(), &Caller{API: f.call, Workspace: "personal"}, args)
	}
	if temporary, lasting := ask("calm-sea"), ask("web"); temporary != "" || lasting == "" {
		t.Errorf("asked %q and %q", temporary, lasting)
	}
	if out, err := run(t, f, "tunnel_delete", `{"tunnel":"calm-sea"}`); err != nil || !strings.Contains(out, `"stopped"`) || len(f.writes()) != 2 {
		t.Errorf("%s %v, wrote %v", out, err, f.writes())
	}
	if _, err := run(t, f, "tunnel_delete", `{"tunnel":"web"}`); err == nil || len(f.writes()) != 3 {
		t.Errorf("a lasting tunnel that changed: %v, wrote %v", err, f.writes())
	}
}

func linkAPI(mode string, policy row) *fakeAPI {
	f := &fakeAPI{}
	tunnel := row{"id": "tunnel_1", "name": "web", "access_mode": mode, "etag": `"e"`, "stable_endpoint": "https://web.example.test", "protocols": []string{"http"}}
	f.answers = map[string]func(Request) (any, error){
		"GET /tunnels": func(Request) (any, error) { return row{"items": []row{tunnel}}, nil },
		"PATCH /tunnels/tunnel_1": func(r Request) (any, error) {
			if r.IfMatch != `"e"` || r.IdempotencyKey == "" {
				return nil, errors.New("no version or key")
			}
			tunnel["access_mode"] = r.Body.(row)["access_mode"]
			policy = row{"configured": true, "audience": "owner", "generation": 8} // the server ends the list
			return tunnel, nil
		},
		"GET /browser-access/policies/tunnel/tunnel_1": func(Request) (any, error) { return policy, nil },
		"PUT /browser-access/policies/tunnel/tunnel_1": func(r Request) (any, error) {
			policy = r.Body.(row)
			policy["configured"], policy["generation"] = true, 8
			return policy, nil
		},
	}
	return f
}

func TestAccessSet(t *testing.T) {
	list := func() row {
		return row{"configured": true, "audience": "specific_emails", "allowed_emails": []string{"a@example.test"}, "generation": 7}
	}
	for name, c := range map[string]struct {
		mode      string
		policy    row
		arguments string
		writes    []string
		wrong     string
	}{
		"make private": {"public", row{}, `{"link":"https://web.example.test/","access":"private"}`,
			[]string{`PATCH /tunnels/tunnel_1 {"access_mode":"private"}`}, ""},
		"add a person": {"private", list(), `{"link":"web","add_people":["B@example.test"]}`,
			[]string{`PUT /browser-access/policies/tunnel/tunnel_1 {"allowed_emails":["a@example.test","b@example.test"],"audience":"specific_emails","expected_generation":7}`}, ""},
		"last person off a private link leaves the owner": {"private", list(), `{"link":"web","remove_people":["a@example.test"]}`,
			[]string{`PUT /browser-access/policies/tunnel/tunnel_1 {"audience":"owner","expected_generation":7}`}, ""},
		"last person off a public link never opens it": {"public", list(), `{"link":"web","remove_people":["a@example.test"]}`, nil, "last person"},
		"only the person, on a private link with a list": {"private", list(), `{"link":"web","access":"private"}`,
			[]string{`PATCH /tunnels/tunnel_1 {"access_mode":"private"}`}, ""},
		"private with people starts a new list": {"private", list(), `{"link":"web","access":"private","add_people":["b@example.test"]}`,
			[]string{`PATCH /tunnels/tunnel_1 {"access_mode":"private"}`, `PUT /browser-access/policies/tunnel/tunnel_1 {"allowed_emails":["b@example.test"],"audience":"specific_emails","expected_generation":8}`}, ""},
		"public is never open for a moment on the way to a list": {"private", list(), `{"link":"web","access":"public","add_people":["b@example.test"]}`, nil, "open to anyone"},
		"access and remove_people contradict":                    {"private", list(), `{"link":"web","access":"private","remove_people":["a@example.test"]}`, nil, "leave remove_people out"},
		"a team link has no list":                                {"team", list(), `{"link":"web","add_people":["b@example.test"]}`, nil, "no list of people"},
	} {
		f := linkAPI(c.mode, c.policy)
		_, err := run(t, f, "access_set", c.arguments)
		if (err == nil) != (c.wrong == "") || err != nil && !strings.Contains(err.Error(), c.wrong) {
			t.Errorf("%s: %v", name, err)
		}
		// expected_generation is written before the body map is reused by the fake, so compare the prefix it had.
		for i, w := range f.writes() {
			w = strings.NewReplacer(`"configured":true,`, "", `,"generation":8`, "").Replace(w)
			if i >= len(c.writes) || w != c.writes[i] {
				t.Errorf("%s: wrote %s", name, w)
			}
		}
		if len(f.writes()) != len(c.writes) {
			t.Errorf("%s: %d writes, want %d", name, len(f.writes()), len(c.writes))
		}
	}
}

// Who can open a private link is its owner alone, unless a team's access rules let others in and no list was saved.
func TestAccessGetSaysWhomAPrivateLinkLetsIn(t *testing.T) {
	ended := row{"configured": true, "audience": "owner", "generation": 8}
	for _, c := range []struct {
		rules  bool
		policy row
		who    string
	}{{false, row{}, "only the owner"}, {true, row{}, "the owner, and whoever an access rule allows"}, {true, ended, "only the owner"}} {
		f := linkAPI("private", c.policy)
		list := f.answers["GET /tunnels"]
		f.answers["GET /tunnels"] = func(r Request) (any, error) {
			page, err := list(r)
			page.(row)["items"].([]row)[0]["open_to_access_rules"] = c.rules
			return page, err
		}
		out, err := run(t, f, "access_get", `{"link":"web"}`)
		if err != nil || !strings.Contains(fmt.Sprint(out), c.who) {
			t.Errorf("access rules %v, list %v: %v, %v; want %q", c.rules, c.policy, out, err, c.who)
		}
	}
}

// An API token may close a link, not see or change who is on its list.
func TestAccessWithAnAPITokenClosesButSeesNoPeople(t *testing.T) {
	needsPerson := func(Request) (any, error) {
		return nil, &Error{Status: http.StatusForbidden, Code: "viewer_policy_needs_person", Message: "Only a signed-in person can see it."}
	}
	f := linkAPI("public", row{})
	f.answers["GET /browser-access/policies/tunnel/tunnel_1"] = needsPerson
	list := f.answers["GET /tunnels"]
	f.answers["GET /tunnels"] = func(r Request) (any, error) {
		page, err := list(r)
		page.(row)["items"].([]row)[0]["allowed_viewers"] = 2
		return page, err
	}
	if out, err := run(t, f, "access_get", `{"link":"web"}`); err != nil || !strings.Contains(fmt.Sprint(out), "the people on its list") {
		t.Errorf("access_get = %v, %v", out, err)
	}
	if _, err := run(t, f, "access_set", `{"link":"web","access":"private","add_people":["a@example.test"]}`); err == nil || !strings.Contains(err.Error(), "signed-in person") || len(f.writes()) != 0 {
		t.Errorf("adding people: %v, wrote %v", err, f.writes())
	}
	if _, err := run(t, f, "access_set", `{"link":"web","access":"private"}`); err != nil || len(f.writes()) != 1 {
		t.Errorf("closing: %v, wrote %v", err, f.writes())
	}
	team := linkAPI("team", row{})
	team.answers["GET /browser-access/policies/tunnel/tunnel_1"] = needsPerson
	if _, err := run(t, team, "access_set", `{"link":"web","access":"private","add_people":["a@example.test"]}`); err == nil || !strings.Contains(err.Error(), "signed-in person") || len(team.writes()) != 0 {
		t.Errorf("adding people to a team link: %v, wrote %v", err, team.writes())
	}
}

// A name an agent gives never reaches another route.
func TestReferencesStayInTheirRoute(t *testing.T) {
	for _, bad := range []string{"", "..", "a/b", `a\b`, " a", "a\n"} {
		if reference("machine", bad) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if got := Path("tunnels", "a/../b?x"); got != "/v1/tunnels/a%2F..%2Fb%3Fx" {
		t.Error(got)
	}
}

func TestFilter(t *testing.T) {
	names := func(f Filter) string {
		tools, err := f.Select(Shared())
		if err != nil {
			return "error: " + err.Error()
		}
		var out []string
		for _, t := range tools {
			out = append(out, t.Name)
		}
		return strings.Join(out, " ")
	}
	if got := names(Filter{Toolsets: []string{"team"}, ReadOnly: true}); got != "team_get" {
		t.Error(got)
	}
	if got := names(Filter{Tools: []string{"tunnel_*"}}); got != "tunnel_list tunnel_get tunnel_create tunnel_update tunnel_delete" {
		t.Error(got)
	}
	for _, f := range []Filter{{Toolsets: []string{"tunnel"}}, {Tools: []string{"exce"}}, {Tools: []string{"["}}, {Tools: []string{"team_invite"}, ReadOnly: true}} {
		if got := names(f); !strings.HasPrefix(got, "error") {
			t.Errorf("%+v served %s", f, got)
		}
	}
}

// With tool search the list stays four tools long, and the reading runner cannot run a tool that changes something.
func TestToolSearch(t *testing.T) {
	var ran []string
	server := NewServer(&mcp.Implementation{Name: "t", Version: "1"}, "Paperboat.", Shared(), true, func(tool Tool) mcp.ToolHandler {
		return func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ran = append(ran, r.Params.Name+string(r.Params.Arguments))
			return TextResult("ok"), nil
		}
	})
	client, serverSide := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(t.Context(), serverSide) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(t.Context(), client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 4 {
		t.Fatalf("%d tools, %v", len(list.Tools), err)
	}
	call := func(name string, args any) (string, bool) {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return result.Content[0].(*mcp.TextContent).Text, result.IsError
	}
	if text, failed := call("tool_search", row{"query": "pause a tunnel"}); failed || !strings.Contains(text, `"name":"tunnel_update"`) || !strings.Contains(text, "expires_in") {
		t.Error(text)
	}
	if text, failed := call("tool_search", row{}); failed || !strings.Contains(text, "team_invite") {
		t.Error(text)
	}
	if text, failed := call("run_read_tool", row{"tool": "tunnel_delete", "arguments": row{"tunnel": "x"}}); !failed {
		t.Errorf("the reading runner ran a deletion: %s", text)
	}
	call("run_change_tool", row{"tool": "tunnel_delete", "arguments": row{"tunnel": "x"}})
	call("run_read_tool", row{"tool": "machine_list"})
	if want := []string{`tunnel_delete{"tunnel":"x"}`, "machine_listnull"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v", ran)
	}
}

// Hosted, a session is its name, state and last activity: Paperboat's servers cannot read the rest. pb mcp asks the
// machine.
func TestSessionListSaysWhatRunsOnlyOnThePersonsComputer(t *testing.T) {
	f := &fakeAPI{answers: map[string]func(Request) (any, error){
		"GET /machines": always(map[string]any{"items": []any{map[string]any{"id": "m1", "alias": "a"}}, "pagination": map[string]any{"total": 1}}),
		"GET /machines/m1/terminal-sessions": always(map[string]any{"items": []any{
			map[string]any{"id": "s1", "name": "build", "state": "running"}, map[string]any{"id": "s2", "name": "old", "state": "closed"}}}),
	}}
	list := tool(t, "session_list")
	args, err := list.Arguments(json.RawMessage(`{"machines":["a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	hosted, err := list.Run(t.Context(), &Caller{API: f.call, Workspace: "personal"}, args)
	if err != nil || !strings.Contains(hosted, "build") || strings.Contains(hosted, "attached") {
		t.Fatalf("hosted = %q, %v", hosted, err)
	}
	local, err := list.Run(t.Context(), &Caller{API: f.call, Workspace: "personal", TerminalDetails: func(_ context.Context, ids []string) map[string]terminaldetails.Session {
		if !slices.Equal(ids, []string{"s1"}) {
			t.Errorf("asked about %v", ids)
		}
		return map[string]terminaldetails.Session{"s1": {Title: "Fixing auth", ForegroundProcess: "claude", CurrentDirectory: "/srv", Participants: &[]terminaldetails.Participant{{}}}}
	}}, args)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Fixing auth", "claude", "/srv", "attached_count"} {
		if !strings.Contains(local, want) {
			t.Errorf("pb mcp left out %q: %s", want, local)
		}
	}
}

func TestTunnelRowOffersFreeOnlyToAWebTunnelItsPlanPaused(t *testing.T) {
	for protocol, offered := range map[string]bool{"http": true, "udp": false} {
		because, _ := tunnelRow(row{"paused_by_plan": true, "protocols": []any{"http", protocol}})["paused_because"].(string)
		if !strings.Contains(because, "after an upgrade") || strings.Contains(because, "another web tunnel") != offered {
			t.Errorf("%s: %q", protocol, because)
		}
	}
}
