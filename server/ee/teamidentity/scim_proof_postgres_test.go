package teamidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// The proofs without an account at a provider: the steps Okta publishes for a SCIM server, an independent checker of the
// standard, and a real authentik that pushes. The last two need what tools/ci/job.sh scim starts.

// The steps of https://developer.okta.com/standards/SCIM/SCIMFiles/Okta-SCIM-20-SPEC-Test.json in their order. Okta asks an
// app's maker to pass them before an integration.
func TestPostgresSCIMOktaPublishedSteps(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "oktaspec")
	f.user("first@" + f.domain) // "at least one user"
	answer := func(method, path, body, token string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, "/scim/v2"+path, strings.NewReader(body))
		r.Header.Set("Authorization", token)
		r.Header.Set("User-Agent", "OKTA SCIM Integration")
		r.Header.Set("Accept", "application/scim+json")
		r.Header.Set("Accept-Charset", "utf-8")
		r.Header.Set("Content-Type", "application/scim+json; charset=utf-8")
		if method == http.MethodPost {
			r.Header.Set("Accept", "application/scim+json; charset=utf-8")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		f.server.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: %v %q", method, path, err, w.Body)
		}
		return w.Code, out
	}
	bearer := "Bearer " + f.token
	named := func(name string) string { return "/Users?filter=" + url.QueryEscape(`userName eq "`+name+`"`) }
	const list, failed, person = "urn:ietf:params:scim:api:messages:2.0:ListResponse", "urn:ietf:params:scim:api:messages:2.0:Error", "urn:ietf:params:scim:schemas:core:2.0:User"
	has := func(out map[string]any, schema string) bool {
		schemas, _ := out["schemas"].([]any)
		for _, s := range schemas {
			if s == schema {
				return true
			}
		}
		return false
	}
	// complete is what Okta wants of every person it reads.
	complete := func(what string, u map[string]any) {
		t.Helper()
		name, _ := u["name"].(map[string]any)
		emails, _ := u["emails"].([]any)
		if u["id"] == "" || u["id"] == nil || u["userName"] == nil || u["active"] == nil || name["familyName"] == nil || name["givenName"] == nil || len(emails) == 0 || emails[0].(map[string]any)["value"] == nil {
			t.Fatalf("%s: %v", what, u)
		}
	}

	status, out := answer("GET", "/Users?count=1&startIndex=1", "", bearer)
	people, _ := out["Resources"].([]any)
	if status != 200 || !has(out, list) || len(people) != 1 {
		t.Fatalf("the first page of people: %d %v", status, out)
	}
	for _, number := range []string{"itemsPerPage", "startIndex", "totalResults"} {
		if _, ok := out[number].(float64); !ok {
			t.Fatalf("%s is no number: %v", number, out)
		}
	}
	complete("the first person", people[0].(map[string]any))
	id := people[0].(map[string]any)["id"].(string)
	if status, out = answer("GET", "/Users/"+id, "", bearer); status != 200 || out["id"] != id {
		t.Fatalf("a person by id: %d %v", status, out)
	}
	complete("a person by id", out)
	email := "Test.User" + f.x + "@" + f.domain
	for _, nobody := range []string{"abcdefgh@atko.example.test", email} {
		if status, out = answer("GET", named(nobody), "", bearer); status != 200 || !has(out, list) || out["totalResults"] != 0.0 {
			t.Fatalf("nobody by name: %d %v", status, out)
		}
	}
	if status, out = answer("GET", "/Users/010101001010101011001010101011", "", bearer); status != 404 || !has(out, failed) || out["detail"] == "" {
		t.Fatalf("nobody by id: %d %v", status, out)
	}
	body := `{"schemas":["` + person + `"],"userName":"` + email + `","name":{"givenName":"Given","familyName":"Family"},"emails":[{"primary":true,"value":"` + email + `","type":"work"}],"displayName":"Given Family","active":true}`
	same := func(what string, want int) {
		t.Helper()
		name, _ := out["name"].(map[string]any)
		if status != want || out["userName"] != email || name["familyName"] != "Family" || name["givenName"] != "Given" || out["active"] != true || !has(out, person) {
			t.Fatalf("%s: %d %v", what, status, out)
		}
	}
	status, out = answer("POST", "/Users", body, bearer)
	same("created", 201)
	status, out = answer("GET", "/Users/"+out["id"].(string), "", bearer)
	same("read back", 200)
	if status, out = answer("POST", "/Users", body, bearer); status != 409 {
		t.Fatalf("created again: %d %v", status, out)
	}
	if status, out = answer("GET", named(strings.ToUpper(email)), "", bearer); status != 200 || out["totalResults"] != 1.0 {
		t.Fatalf("by name in capitals: %d %v", status, out)
	}
	if status, out = answer("GET", "/Groups", "", bearer); status != 200 || out["Resources"] == nil {
		t.Fatalf("groups: %d %v", status, out)
	}
	if status, out = answer("GET", named(email), "", "Bearer wrong"); status != 401 || !has(out, failed) || out["detail"] == "" || out["status"] != "401" {
		t.Fatalf("a wrong token: %d %v", status, out)
	}
	if status, out = answer("GET", "/Users/00919288221112222", "", bearer); status != 404 || !has(out, failed) || out["detail"] == "" || out["status"] != "404" {
		t.Fatalf("nobody by id: %d %v", status, out)
	}
}

// listen serves the team's SCIM address to other programs of this machine and writes down every request.
func (f *scimFixture) listen(host string) (address string, seen func() []string) {
	f.t.Helper()
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		f.t.Fatal(err)
	}
	var mu sync.Mutex
	var lines []string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		f.server.ServeHTTP(answer, r)
		mu.Lock()
		lines = append(lines, fmt.Sprintf("%d %s %s %.600s -> %.600s", answer.Code, r.Method, r.URL, body, answer.Body))
		mu.Unlock()
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	f.t.Cleanup(server.Close)
	return fmt.Sprintf("http://%s:%d/scim/v2", host, listener.Addr().(*net.TCPAddr).Port), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

// scim2-tester (https://github.com/python-scim/scim2-tester) reads what this server says about itself and checks all of it
// against RFC 7643 and 7644.
func TestPostgresSCIMProofScim2Tester(t *testing.T) {
	python := os.Getenv("PAPERBOAT_TEST_SCIM2_TESTER_PYTHON")
	if python == "" {
		t.Skip("PAPERBOAT_TEST_SCIM2_TESTER_PYTHON: a Python with scim2-tester")
	}
	f := newSCIMFixture(t, testStore(t), "tester")
	address, seen := f.listen("127.0.0.1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, python, "testdata/run_scim2_tester.py", address, f.token).CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Errorf("scim2-tester: %v\n%s", err, strings.Join(seen(), "\n"))
	}
}

// authentik is a real provider's program in a container, asked over its own API.
type authentik struct {
	t          *testing.T
	url, token string
}

func (a authentik) call(method, path string, in, out any) {
	a.t.Helper()
	var body io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		body = bytes.NewReader(raw)
	}
	r, err := http.NewRequest(method, a.url+"/api/v3/"+path, body)
	if err != nil {
		a.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+a.token)
	r.Header.Set("Content-Type", "application/json")
	answer, err := (&http.Client{Timeout: time.Minute}).Do(r)
	if err != nil {
		a.t.Fatal(err)
	}
	defer answer.Body.Close()
	raw, _ := io.ReadAll(answer.Body)
	if answer.StatusCode >= 300 {
		a.t.Fatalf("authentik %s %s: %d %s", method, path, answer.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			a.t.Fatalf("authentik %s %s: %v %s", method, path, err, raw)
		}
	}
}

// A real authentik pushes to this server: what is there already with its first full sync, then every change.
func TestPostgresSCIMProofAuthentik(t *testing.T) {
	a := authentik{t: t, url: os.Getenv("PAPERBOAT_TEST_AUTHENTIK_URL"), token: os.Getenv("PAPERBOAT_TEST_AUTHENTIK_TOKEN")}
	if a.url == "" {
		t.Skip("PAPERBOAT_TEST_AUTHENTIK_URL: a running authentik")
	}
	f := newSCIMFixture(t, testStore(t), "realak")
	address, seen := f.listen(os.Getenv("PAPERBOAT_TEST_AUTHENTIK_SEES_US_AS"))
	t.Cleanup(func() {
		for _, line := range seen() {
			t.Log(line)
		}
	})
	until := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Minute); !done(); time.Sleep(500 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("authentik did not bring this in 3 minutes: %s", what)
			}
			f.sync()
		}
	}
	type made struct {
		PK any `json:"pk"`
	}
	person := func(name string) (pk any, account string) {
		t.Helper()
		account = "scim_" + name + "_" + f.x
		f.connected(account, name+"@"+f.domain)
		var out made
		a.call("POST", "core/users/", map[string]any{"username": name + f.x, "name": name + " Person", "email": name + "@" + f.domain, "is_active": true}, &out)
		return out.PK, account
	}
	path := func(kind string, pk any, rest string) string {
		if n, ok := pk.(float64); ok {
			pk = int64(n)
		}
		return fmt.Sprintf("%s/%v/%s", kind, pk, rest)
	}

	ann, annHere := person("ann")
	bob, bobHere := person("bob")
	var group made
	a.call("POST", "core/groups/", map[string]any{"name": "Engineers " + f.x, "users": []any{ann}}, &group)
	mapping := func(managed string) []any {
		t.Helper()
		var found struct{ Results []made }
		a.call("GET", "propertymappings/provider/scim/?managed="+url.QueryEscape(managed), nil, &found)
		if len(found.Results) != 1 {
			t.Fatalf("authentik has no mapping %s", managed)
		}
		return []any{found.Results[0].PK}
	}
	var provider made
	a.call("POST", "providers/scim/", map[string]any{"name": "ours " + f.x, "url": address, "token": f.token,
		"property_mappings": mapping("goauthentik.io/providers/scim/user"), "property_mappings_group": mapping("goauthentik.io/providers/scim/group")}, &provider)
	a.call("POST", "core/applications/", map[string]any{"name": "ours " + f.x, "slug": "ours-" + f.x, "backchannel_providers": []any{provider.PK}}, nil)
	a.call("PATCH", path("providers/scim", provider.PK, ""), map[string]any{"name": "ours " + f.x}, nil) // saved with its application: syncs now, not within the hour

	groupID := ""
	until("the first full sync", func() bool {
		_ = f.store.SQL().QueryRowContext(context.Background(), `SELECT g.id FROM paperboat.team_scim_groups g JOIN paperboat.team_scim_members m ON (m.team_id,m.group_id)=(g.team_id,g.id) WHERE g.team_id=$1 AND g.name=$2`, f.team, "Engineers "+f.x).Scan(&groupID)
		return groupID != "" && f.role(annHere) == "member" && f.role(bobHere) == "member"
	})
	f.maps(groupID, "auditor")
	until("a role from the group", func() bool { return f.role(annHere) == "auditor" })

	a.call("PATCH", path("core/users", ann, ""), map[string]any{"name": "Ann Renamed"}, nil)
	until("a new name", func() bool {
		return f.count(`SELECT count(*) FROM paperboat.team_scim_users WHERE team_id=$1 AND email=$2 AND attributes::text LIKE '%Ann Renamed%'`, f.team, "ann@"+f.domain) == 1
	})
	a.call("POST", path("core/groups", group.PK, "add_user/"), map[string]any{"pk": bob}, nil)
	until("a person added to the group", func() bool { return f.role(bobHere) == "auditor" })
	a.call("POST", path("core/groups", group.PK, "remove_user/"), map[string]any{"pk": bob}, nil)
	until("a person removed from the group", func() bool { return f.role(bobHere) == "member" && f.role(annHere) == "auditor" })

	a.call("PATCH", path("core/users", ann, ""), map[string]any{"is_active": false}, nil)
	until("a deactivated person", func() bool { return f.role(annHere) == "" })
	a.call("PATCH", path("core/users", ann, ""), map[string]any{"is_active": true}, nil)
	until("the person again", func() bool { return f.role(annHere) != "" })

	a.call("DELETE", path("core/groups", group.PK, ""), nil, nil)
	until("a deleted group", func() bool {
		return f.count(`SELECT count(*) FROM paperboat.team_scim_groups WHERE team_id=$1 AND id=$2`, f.team, groupID) == 0
	})
	a.call("DELETE", path("core/users", bob, ""), nil, nil)
	until("a deleted person", func() bool { return f.role(bobHere) == "" })
	if f.role(f.owner) != "admin" {
		t.Errorf("the owner is %q now", f.role(f.owner))
	}
	for _, line := range seen() {
		// A 404 is the answer to "is it there"; anything else refused is a request this server should have understood.
		if status := line[:3]; status >= "400" && !strings.HasPrefix(line, "404 GET") {
			t.Errorf("refused: %s", line)
		}
	}
}
