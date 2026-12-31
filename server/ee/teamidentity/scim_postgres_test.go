package teamidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// scimFixture is a paid team with an owner, whose provider talks to the SCIM server over HTTP.
type scimFixture struct {
	t                      *testing.T
	store                  *db.DB
	s                      *Service
	seats                  *fakeSeats
	server                 http.Handler
	x, team, owner, domain string
	token                  string
}

func newSCIMFixture(t *testing.T, store *db.DB, name string) *scimFixture {
	t.Helper()
	x := name + fmt.Sprint(time.Now().UnixNano())
	f := &scimFixture{t: t, store: store, seats: &fakeSeats{db: store}, x: x, team: "scim-" + x, owner: "scim_owner_" + x, domain: x + ".test"}
	f.person(f.owner, "owner@"+f.domain)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'SCIM team')`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active',2,now()-interval '1 day',now()+interval '30 days')`, f.team)
	f.exec(`INSERT INTO paperboat.team_sso_domains(domain,team_id,source) VALUES($1,$2,'dns')`, f.domain, f.team)
	f.exec(`INSERT INTO paperboat.team_oidc_providers(team_id,live,kind,issuer,client_id,client_secret_cipher) VALUES($1,true,'okta',$2,'client','')`, f.team, f.issuer())
	f.s = New(store, nil, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", f.seats)
	f.s.ConfigureSCIM("https://api.example.test")
	var err error
	if f.server, err = f.s.SCIMHandler(SCIMLimits{Failures: ratelimit.New(60, 5, 100), Requests: ratelimit.New(60000, 10000, 100), Address: func(*http.Request) string { return "client" }}); err != nil {
		t.Fatal(err)
	}
	made, err := f.s.CreateSCIMToken(context.Background(), f.owner, f.team)
	if err != nil || made.BaseURL != "https://api.example.test/scim/v2" || !strings.HasPrefix(made.Token, scimTokenPrefix) || !made.Status.Directory.Enabled {
		t.Fatalf("token: %+v %v", made, err)
	}
	f.token = made.Token
	return f
}

func (f *scimFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *scimFixture) person(id, email string) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,$2,'active',true)`, id, email)
}

func (f *scimFixture) issuer() string { return "https://" + f.domain }

// connected is a person who has signed in at the team's company before: the sync adds them without asking.
func (f *scimFixture) connected(id, email string) {
	f.t.Helper()
	f.person(id, email)
	f.exec(`INSERT INTO paperboat.team_company_identities(team_id,issuer,subject,account_id,email,work) VALUES($1,$2,$3,$3,$4,false)`, f.team, f.issuer(), id, email)
}

func (f *scimFixture) call(method, path, body string) (int, map[string]any) {
	f.t.Helper()
	r := httptest.NewRequest(method, "/scim/v2"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+f.token)
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			f.t.Fatalf("%s %s: %q", method, path, w.Body)
		}
	}
	return w.Code, out
}

func (f *scimFixture) want(status int, method, path, body string) map[string]any {
	f.t.Helper()
	got, out := f.call(method, path, body)
	if got != status {
		f.t.Fatalf("%s %s = %d %v, want %d", method, path, got, out, status)
	}
	return out
}

// user creates a user as Okta does and returns its id.
func (f *scimFixture) user(email string) string {
	f.t.Helper()
	return f.want(201, "POST", "/Users", oktaUser(email))["id"].(string)
}

func oktaUser(email string) string {
	return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"` + email + `","name":{"givenName":"Test","familyName":"User"},
	 "emails":[{"primary":true,"value":"` + email + `","type":"work"}],"displayName":"Test User","locale":"en-US","externalId":"okta-` + email + `","groups":[],"password":"1mz050nq","active":true}`
}

func (f *scimFixture) sync() {
	f.t.Helper()
	if err := f.s.SyncSCIM(context.Background(), f.team); err != nil {
		f.t.Fatal(err)
	}
}

// role is the account's role in the team, or empty.
func (f *scimFixture) role(account string) (role string) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT coalesce((SELECT role FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active),'')`, f.team, account).Scan(&role); err != nil {
		f.t.Fatal(err)
	}
	return role
}

func (f *scimFixture) count(q string, args ...any) (n int) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *scimFixture) logged(action, account, reason string) int {
	f.t.Helper()
	return f.count(`SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type=$2 AND metadata->>'target_account'=$3 AND coalesce(metadata->>'reason','')=$4 AND actor_type='directory'`, f.team, action, account, reason)
}

func (f *scimFixture) invitation(user string) (id string) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT coalesce(max(invitation_id),'') FROM paperboat.team_invitations WHERE team_id=$1 AND directory_user_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, f.team, user).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

const patchOp = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[%s]}`

func patch(operations string) string { return fmt.Sprintf(patchOp, operations) }

// What Okta sends, from its first connection to removing people.
func TestPostgresSCIMOkta(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "okta")
	alice := "scim_alice_" + f.x
	email := "alice@" + f.domain
	f.connected(alice, email)
	lookup := "/Users?filter=" + url.QueryEscape(`userName eq "`+email+`"`) + "&startIndex=1&count=100"
	if out := f.want(200, "GET", lookup, ""); out["totalResults"] != 0.0 || out["Resources"] == nil {
		t.Fatalf("nobody yet: %v", out)
	}
	made := f.want(201, "POST", "/Users", oktaUser(email))
	id := made["id"].(string)
	raw, _ := json.Marshal(made)
	if made["userName"] != email || made["externalId"] != "okta-"+email || made["active"] != true || strings.Contains(string(raw), "1mz050nq") {
		t.Fatalf("created: %s", raw)
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_scim_users WHERE team_id=$1 AND attributes::text LIKE '%1mz050nq%'`, f.team); n != 0 {
		t.Fatal("the password was stored")
	}
	f.want(409, "POST", "/Users", oktaUser(strings.ToUpper(email))) // sent twice
	if out := f.want(200, "GET", lookup, ""); out["totalResults"] != 1.0 {
		t.Fatalf("lookup: %v", out)
	}
	f.sync()
	if f.role(alice) != "member" || f.logged("directory.member_added", alice, "") != 1 {
		t.Fatalf("alice after the sync: %q", f.role(alice))
	}

	// A group with a role; the highest of several counts.
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Admins","members":[]}`)["id"].(string)
	finance := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Finance","members":[{"value":"`+id+`","display":"`+email+`"}]}`)["id"].(string)
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"add","path":"members","value":[{"value":"`+id+`","display":"`+email+`"}]}`))
	st, err := f.s.UpdateDirectory(context.Background(), f.owner, f.team, DirectorySettings{GroupRoles: map[string]string{group: "admin", finance: "billing"}})
	if err != nil || len(st.Directory.Groups) != 2 || st.Directory.Groups[0].Members != 1 || st.Directory.Groups[0].Role != "admin" {
		t.Fatalf("mapping: %+v %v", st.Directory, err)
	}
	if _, err = f.s.UpdateDirectory(context.Background(), f.owner, f.team, DirectorySettings{GroupRoles: map[string]string{group: "owner"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a group gave the owner role: %v", err)
	}
	if f.sync(); f.role(alice) != "admin" {
		t.Fatalf("two groups: %q", f.role(alice))
	}
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"remove","path":"members[value eq \"`+id+`\"]"}`))
	if f.sync(); f.role(alice) != "billing" {
		t.Fatalf("out of the admins: %q", f.role(alice))
	}
	// Okta renames with the id in the value, and replaces a group whole.
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"replace","value":{"id":"`+group+`","displayName":"Administrators"}}`))
	if out := f.want(200, "PUT", "/Groups/"+group, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Administrators","members":[{"value":"`+id+`"}]}`); out["displayName"] != "Administrators" || len(out["members"].([]any)) != 1 {
		t.Fatalf("group: %v", out)
	}
	if f.sync(); f.role(alice) != "admin" {
		t.Fatalf("renamed and refilled: %q", f.role(alice))
	}

	// Deactivated: out in the same request, without a sync. Sent again, nothing more happens.
	f.exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,team_id,name,source,canonical,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,$3,'r','','{"expires":"90d"}',sha256(convert_to($1,'UTF8')),now()+interval '1 day')`, "recipe_"+f.x, alice, f.team)
	off := patch(`{"op":"replace","value":{"active":false}}`)
	if out := f.want(200, "PATCH", "/Users/"+id, off); out["active"] != false {
		t.Fatalf("deactivated: %v", out)
	}
	f.want(200, "PATCH", "/Users/"+id, off)
	if f.role(alice) != "" || f.logged("directory.member_removed", alice, reasonDeactivated) != 1 || f.count(`SELECT count(*) FROM paperboat.recipes WHERE id=$1 AND revoked_at IS NOT NULL`, "recipe_"+f.x) != 1 {
		t.Fatalf("after deactivation: role %q", f.role(alice))
	}
	if f.count(`SELECT count(*) FROM paperboat.users WHERE id=$1 AND status='active'`, alice) != 1 {
		t.Fatal("the private account is gone")
	}
	// Active again: back, with the role of the groups.
	f.want(200, "PUT", "/Users/"+id, oktaUser(email))
	if f.sync(); f.role(alice) != "admin" {
		t.Fatalf("reactivated: %q", f.role(alice))
	}
	f.want(204, "DELETE", "/Users/"+id, "")
	f.want(404, "DELETE", "/Users/"+id, "")
	f.want(404, "GET", "/Users/"+id, "")
	if f.role(alice) != "" || f.logged("directory.member_removed", alice, reasonDeleted) != 1 {
		t.Fatalf("after deletion: %q", f.role(alice))
	}
}

// What Entra sends: capital operations, "False" as text, members to remove in the value, its own extension and filters.
func TestPostgresSCIMEntra(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "entra")
	bob := "scim_bob_" + f.x
	email := "bob@" + f.domain
	f.connected(bob, email)
	made := f.want(201, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"],
	 "externalId":"0a21f0f2-8d2a-4f8e-bf98-7363c4aed4ef","userName":"Bob_UPN@`+f.domain+`","active":true,"emails":[{"primary":true,"type":"work","value":"`+email+`"}],
	 "meta":{"resourceType":"User"},"name":{"formatted":"givenName familyName","familyName":"familyName","givenName":"givenName"},"roles":[],
	 "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User":{"department":"D"}}`)
	id := made["id"].(string)
	for _, query := range []string{`externalId eq "0a21f0f2-8d2a-4f8e-bf98-7363c4aed4ef"`, `userName eq "bob_upn@` + f.domain + `"`, `emails.value eq "` + email + `"`} {
		if out := f.want(200, "GET", "/Users?filter="+url.QueryEscape(query), ""); out["totalResults"] != 1.0 {
			t.Fatalf("%s: %v", query, out)
		}
	}
	off := f.want(201, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"off@`+f.domain+`","active":false}`)["id"]
	for query, who := range map[string]any{"active eq true": id, "active eq false": off, `active eq false and userName eq "off@` + f.domain + `"`: off} {
		if out := f.want(200, "GET", "/Users?filter="+url.QueryEscape(query), ""); out["totalResults"] != 1.0 || out["Resources"].([]any)[0].(map[string]any)["id"] != who {
			t.Fatalf("%s: %v", query, out)
		}
	}
	for _, query := range []string{`userName co "b"`, "active ne true", `active eq "true"`, "userName eq true"} {
		f.want(400, "GET", "/Users?filter="+url.QueryEscape(query), "")
	}
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"Replace","path":"name.familyName","value":"New"},{"op":"Add","path":"title","value":"Boss"},
	 {"op":"Add","path":"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department","value":"X"}`))
	if out := f.want(200, "GET", "/Users/"+id, ""); out["name"].(map[string]any)["familyName"] != "New" {
		t.Fatalf("patched: %v", out)
	}
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group","http://schemas.microsoft.com/2006/11/ResourceManagement/ADSCIM/2.0/Group"],"externalId":"8aa1a0c0","displayName":"Staff","meta":{"resourceType":"Group"}}`)["id"].(string)
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"Add","path":"members","value":[{"$ref":null,"value":"`+id+`"}]}`))
	if out := f.want(200, "GET", "/Groups?excludedAttributes=members&filter="+url.QueryEscape(`displayName eq "staff"`), ""); out["totalResults"] != 1.0 || out["Resources"].([]any)[0].(map[string]any)["members"] != nil {
		t.Fatalf("groups without members: %v", out)
	}
	if out := f.want(200, "GET", "/Groups/"+group, ""); len(out["members"].([]any)) != 1 || out["externalId"] != "8aa1a0c0" {
		t.Fatalf("group: %v", out)
	}
	yes := true
	if _, err := f.s.UpdateDirectory(context.Background(), f.owner, f.team, DirectorySettings{MappedOnly: &yes, GroupRoles: map[string]string{group: "auditor"}}); err != nil {
		t.Fatal(err)
	}
	if f.sync(); f.role(bob) != "auditor" {
		t.Fatalf("bob: %q", f.role(bob))
	}
	// Out of the only mapped group, with the member in the value.
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"Remove","path":"members","value":[{"$ref":null,"value":"`+id+`"}]}`))
	if f.sync(); f.role(bob) != "" || f.logged("directory.member_removed", bob, reasonNoGroup) != 1 {
		t.Fatalf("out of the group: %q", f.role(bob))
	}
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"Add","path":"members","value":[{"value":"`+id+`"}]}`))
	if f.sync(); f.role(bob) != "auditor" {
		t.Fatalf("back in the group: %q", f.role(bob))
	}
	if out := f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"Replace","path":"active","value":"False"}`)); out["active"] != false || f.role(bob) != "" {
		t.Fatalf("deactivated: %v, role %q", out, f.role(bob))
	}
	f.want(204, "DELETE", "/Groups/"+group, "")
	for path, field := range map[string]string{"/ServiceProviderConfig": "patch", "/Schemas": "Resources", "/ResourceTypes": "Resources"} {
		if out := f.want(200, "GET", path, ""); out[field] == nil {
			t.Fatalf("%s: %v", path, out)
		}
		f.want(405, "POST", path, "{}")
	}
	config := f.want(200, "GET", "/ServiceProviderConfig", "")
	if scheme := config["authenticationSchemes"].([]any)[0].(map[string]any); config["documentationUri"] != nil || scheme["specUri"] != nil || scheme["name"] == "" {
		t.Fatalf("an empty address: %v", config)
	}
}

// What scim2-tester found: the server publishes what it keeps, takes the rest all the same, and gives what is asked for.
func TestPostgresSCIMAnswersWhatIsAsked(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "asked")
	keys := func(out map[string]any) string {
		names := slices.Sorted(maps.Keys(out))
		return strings.Join(names, " ")
	}
	attributes := map[string]string{}
	for _, item := range f.want(200, "GET", "/Schemas", "")["Resources"].([]any) {
		published, names := item.(map[string]any), []string{}
		for _, one := range published["attributes"].([]any) {
			names = append(names, one.(map[string]any)["name"].(string))
		}
		slices.Sort(names)
		attributes[published["id"].(string)] = strings.Join(names, " ")
	}
	if got := attributes["urn:ietf:params:scim:schemas:core:2.0:User"]; got != "active displayName emails externalId name userName" && got != "active displayName emails name userName" {
		t.Fatalf("published for a user: %q", got)
	}
	const extension = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	if _, there := attributes[extension]; there {
		t.Fatalf("published: %v", attributes)
	}
	for _, item := range f.want(200, "GET", "/ResourceTypes", "")["Resources"].([]any) {
		if item.(map[string]any)["schemaExtensions"] != nil {
			t.Fatalf("an extension is offered: %v", item)
		}
	}

	id := f.user("ann@" + f.domain)
	if named := f.want(200, "GET", "/Users/"+id, "")["schemas"].([]any); len(named) != 1 || named[0] == extension {
		t.Errorf("schemas of a person: %v", named)
	}
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"G","externalId":"x","members":[{"value":"`+id+`"}]}`)["id"].(string)
	for query, want := range map[string]string{
		"/Users/" + id + "?attributes=userName":                                                "id schemas userName",
		"/Users/" + id + "?attributes=name.givenName,active":                                   "active id name schemas",
		"/Users/" + id + "?attributes=urn:ietf:params:scim:schemas:core:2.0:User:emails":       "emails id schemas",
		"/Users/" + id + "?excludedAttributes=emails,name,name.givenName,id,meta":              "active displayName externalId id schemas userName",
		"/Groups/" + group + "?attributes=urn:ietf:params:scim:schemas:core:2.0:Group:members": "id members schemas",
		"/Groups/" + group + "?excludedAttributes=members":                                     "displayName externalId id meta schemas",
	} {
		if got := keys(f.want(200, "GET", query, "")); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
	if name := f.want(200, "GET", "/Users/"+id+"?attributes=name.givenName", "")["name"]; keys(name.(map[string]any)) != "givenName" {
		t.Errorf("a part of the name: %v", name)
	}
	list := f.want(200, "GET", "/Users?attributes=userName", "")
	if list["totalResults"] != 1.0 || keys(list["Resources"].([]any)[0].(map[string]any)) != "id schemas userName" {
		t.Errorf("a list: %v", list)
	}

	// Not kept, and no reason to refuse a provider's standard settings.
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"add","path":"nickName","value":"A"},{"op":"add","path":"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department","value":"X"}`))
	for _, operation := range []string{`{"op":"add","path":"` + extension + `","value":{"department":"X"}}`, `{"op":"Replace","path":"` + extension + `","value":{}}`, `{"op":"remove","path":"` + extension + `"}`} {
		f.want(200, "PATCH", "/Users/"+id, patch(operation))
	}
	if out := f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"add","path":"`+extension+`","value":{}},{"op":"replace","path":"displayName","value":"Ann"}`)); out["displayName"] != "Ann" {
		t.Errorf("the change after the extension: %v", out)
	}
	f.want(400, "PATCH", "/Users/"+id, patch(`{"op":"add","path":"`+extension+`","value":"X"}`))
	member := f.want(200, "GET", "/Groups/"+group, "")["members"].([]any)[0].(map[string]any)
	if member["value"] != id || member["type"] != "User" || member["$ref"] != "https://api.example.test/scim/v2/Users/"+id {
		t.Errorf("a member: %v", member)
	}
	if out := f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"remove","path":"name"}`)); out["name"] != nil {
		t.Errorf("a removed name: %v", out["name"])
	}
	for path, name := range map[string]string{"/Users/" + id: "userName", "/Groups/" + group: "displayName"} {
		if out := f.want(400, "PATCH", path, patch(`{"op":"remove","path":"`+name+`"}`)); out["scimType"] != "mutability" {
			t.Errorf("%s removed: %v", name, out)
		}
	}
	// "active" without a value keeps a deactivated person out.
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"replace","path":"active","value":false}`))
	if out := f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"remove","path":"active"}`)); out["active"] != false {
		t.Errorf("active removed: %v", out["active"])
	}
}

// Wrong, broken and foreign requests change nothing.
func TestPostgresSCIMRefusals(t *testing.T) {
	store := testStore(t)
	a, b := newSCIMFixture(t, store, "teama"), newSCIMFixture(t, store, "teamb")
	carol := "scim_carol_" + b.x
	b.connected(carol, "carol@"+b.domain)
	id := b.user("carol@" + b.domain)
	b.sync()
	group := a.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"G"}`)["id"].(string)
	// Team A reaches nothing of team B.
	a.want(404, "GET", "/Users/"+id, "")
	a.want(404, "DELETE", "/Users/"+id, "")
	a.want(404, "PATCH", "/Users/"+id, patch(`{"op":"replace","value":{"active":false}}`))
	a.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"add","path":"members","value":[{"value":"`+id+`"}]}`))
	if n := a.count(`SELECT count(*) FROM paperboat.team_scim_members WHERE user_id=$1`, id); n != 0 {
		t.Fatal("a group of one team holds a person of another")
	}
	// Somebody of a domain that is B's is only invited by A, never added, and A's word ends nothing at B.
	foreign := a.user("carol@" + b.domain)
	a.sync()
	if a.role(carol) != "" || a.invitation(foreign) == "" {
		t.Fatal("a team added somebody of another company by itself")
	}
	a.want(204, "DELETE", "/Users/"+foreign, "")
	if a.invitation(foreign) != "" || b.role(carol) != "member" {
		t.Fatalf("after the deletion at A: invitation %q, role at B %q", a.invitation(foreign), b.role(carol))
	}
	for _, body := range []string{"", "{", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"]}`, `{"userName":"x@example.test"}`,
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":7}`, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"` + strings.Repeat("x", 400) + `"}`} {
		a.want(400, "POST", "/Users", body)
	}
	a.want(413, "POST", "/Users", `{"userName":"`+strings.Repeat("x", 1<<20)+`"}`)
	a.want(400, "PATCH", "/Groups/"+group, patch(`{"op":"remove","path":"members[value sw \"scu\"]"}`))
	// Half of a request is nothing: the second operation fails, so the first is not kept.
	a.want(400, "PATCH", "/Groups/"+group, patch(`{"op":"replace","path":"displayName","value":"Changed"},{"op":"add","path":"members","value":[{"value":""}]}`))
	if out := a.want(200, "GET", "/Groups/"+group, ""); out["displayName"] != "G" {
		t.Fatalf("half a request was kept: %v", out)
	}

	// Two tokens at most; a removed one ends at once, and guesses are slowed down.
	second, err := a.s.CreateSCIMToken(context.Background(), a.owner, a.team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.s.CreateSCIMToken(context.Background(), a.owner, a.team); !errors.Is(err, ErrSCIMTokens) {
		t.Fatalf("third token: %v", err)
	}
	if n := a.count(`SELECT count(*) FROM paperboat.team_scim_tokens WHERE team_id=$1 AND position(convert_to($2,'UTF8') in secret_hash)>0`, a.team, second.Token); n != 0 {
		t.Fatal("the token itself is stored")
	}
	old := second.Status.Directory.Tokens[0].ID
	if _, err = b.s.RemoveSCIMToken(context.Background(), b.owner, b.team, old); !errors.Is(err, ErrSCIMOff) {
		t.Fatalf("another team removed the token: %v", err)
	}
	if _, err = a.s.RemoveSCIMToken(context.Background(), a.owner, a.team, old); err != nil {
		t.Fatal(err)
	}
	first := a.token
	a.want(401, "GET", "/Users", "")
	a.token = second.Token
	a.want(200, "GET", "/Users", "")
	a.token = first
	for range 5 {
		a.call("GET", "/Users", "")
	}
	a.want(429, "GET", "/Users", "")

	// A deleted team's token is nothing.
	b.exec(`UPDATE paperboat.teams SET deleted_at=now() WHERE team_id=$1`, b.team)
	b.want(401, "GET", "/Users", "")
}

// Whom the sync adds, invites, leaves alone and never touches; seats are bought once and before anybody joins.
func TestPostgresSCIMMembership(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	f := newSCIMFixture(t, store, "people")
	people := teams.NewService(store)
	elsewhere := "elsewhere" + f.x + ".test"
	carol, erin, frank, hand := "scim_carol_"+f.x, "scim_erin_"+f.x, "scim_frank_"+f.x, "scim_hand_"+f.x
	f.connected(carol, "carol@"+f.domain)
	f.person(erin, "erin@"+elsewhere)
	f.person(frank, "frank@"+elsewhere)
	f.person(hand, "hand@"+f.domain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, hand)
	ownerID, carolID, erinID, frankID, newID := f.user("owner@"+f.domain), f.user("carol@"+f.domain), f.user("erin@"+elsewhere), f.user("frank@"+elsewhere), f.user("new@"+f.domain)
	twin := f.want(201, "POST", "/Users", strings.Replace(oktaUser("carol@"+f.domain), `"userName":"carol@`, `"userName":"carol-twin@`, 1))["id"].(string)
	f.sync()
	if f.role(carol) != "member" || f.role(erin) != "" || f.role(frank) != "" || f.role(f.owner) != "admin" || f.role(hand) != "member" {
		t.Fatalf("after the sync: carol %q erin %q frank %q owner %q hand %q", f.role(carol), f.role(erin), f.role(frank), f.role(f.owner), f.role(hand))
	}
	if len(f.seats.calls) != 1 || f.seats.calls[0] < 6 {
		t.Fatalf("seats: %v", f.seats.calls)
	}
	generation := f.count(`SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team)
	if f.sync(); f.count(`SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team) != generation || len(f.seats.calls) != 1 {
		t.Fatal("a sync with nothing new changed the team")
	}
	// Two users with one address: only the one that is linked ends the membership.
	linked := f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND directory_user_id=$3`, f.team, carol, carolID)
	other := map[int]string{1: twin, 0: carolID}[linked]
	if f.want(204, "DELETE", "/Users/"+other, ""); f.role(carol) != "member" {
		t.Fatal("the other user with her address took carol out")
	}
	if linked == 0 {
		carolID = twin
	}
	// The owner stays whatever the provider says, and the log says so.
	f.want(200, "PATCH", "/Users/"+ownerID, patch(`{"op":"replace","value":{"active":false}}`))
	if f.sync(); f.role(f.owner) != "admin" || f.logged("directory.owner_kept", f.owner, reasonDeactivated) != 1 {
		t.Fatalf("owner: %q", f.role(f.owner))
	}
	// Signing in accepts the invitation only in a domain the team proved.
	accept := func(account, email string) {
		t.Helper()
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			return teams.AcceptDirectoryInvitationsTx(ctx, tx, account, email)
		}); err != nil {
			t.Fatal(err)
		}
	}
	newcomer := "scim_new_" + f.x
	f.person(newcomer, "new@"+f.domain)
	f.exec(`UPDATE paperboat.team_invitations SET expires_at=now()-interval '1 minute' WHERE invitation_id=$1`, f.invitation(newID))
	if accept(newcomer, "new@"+f.domain); f.role(newcomer) != "" {
		t.Fatal("an invitation that ran out was accepted by signing in")
	}
	f.exec(`UPDATE paperboat.team_invitations SET expires_at=now()+interval '1 day' WHERE team_id=$1 AND directory_user_id=$2`, f.team, newID)
	accept(newcomer, "new@"+f.domain)
	accept(erin, "erin@"+elsewhere)
	if f.role(newcomer) != "member" || f.role(erin) != "" || f.invitation(newID) != "" {
		t.Fatalf("signing in: newcomer %q, erin %q", f.role(newcomer), f.role(erin))
	}
	if _, err := people.Accept(ctx, erin, f.invitation(erinID), teams.AcceptRequest{OperationID: "op_accept_" + f.x}); err != nil {
		t.Fatal(err)
	}
	if _, err := people.DeclineInvitation(ctx, frank, f.invitation(frankID), teams.AcceptRequest{OperationID: "op_decline_" + f.x}); err != nil {
		t.Fatal(err)
	}
	f.want(200, "PATCH", "/Users/"+frankID, patch(`{"op":"replace","value":{"displayName":"Frank"}}`))
	if f.sync(); f.role(erin) != "member" || f.invitation(frankID) != "" {
		t.Fatalf("accepted %q, declined and asked again %q", f.role(erin), f.invitation(frankID))
	}
	// Who leaves by themselves is left alone, until the provider lists them anew.
	current, err := people.Get(ctx, carol, f.team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = people.Mutate(ctx, carol, f.team, teams.MutationRequest{OperationID: "op_leave_" + f.x, ExpectedGeneration: current.Generation, Action: "leave"}); err != nil {
		t.Fatal(err)
	}
	f.want(200, "PATCH", "/Users/"+carolID, patch(`{"op":"replace","value":{"displayName":"Carol"}}`))
	if f.sync(); f.role(carol) != "" {
		t.Fatal("the sync took back somebody who left")
	}
	f.want(204, "DELETE", "/Users/"+carolID, "")
	f.sync()
	carolID = f.user("carol@" + f.domain)
	if f.sync(); f.role(carol) != "" || f.invitation(carolID) == "" {
		t.Fatal("somebody listed anew is asked, as their connection ended when they left")
	}
	if accept(carol, "carol@"+f.domain); f.role(carol) != "member" {
		t.Fatal("somebody listed anew did not join by signing in")
	}
	// A member added by hand leaves with the company too, even before a sync linked them.
	handID := f.user("hand@" + f.domain)
	if f.want(204, "DELETE", "/Users/"+handID, ""); f.role(hand) != "" {
		t.Fatal("a member the company removed stayed")
	}
	// Without a paid plan nobody joins, and leaving still works.
	f.exec(`UPDATE paperboat.billing_workspaces SET state='canceled' WHERE team_id=$1`, f.team)
	late := "scim_late_" + f.x
	f.connected(late, "late@"+f.domain)
	f.user("late@" + f.domain)
	f.want(204, "DELETE", "/Users/"+erinID, "")
	if err = f.s.SyncSCIM(ctx, f.team); !errors.Is(err, ErrNeedsPlan) || f.role(late) != "" || f.role(erin) != "" {
		t.Fatalf("without a plan: %v, late %q, erin %q", err, f.role(late), f.role(erin))
	}
	f.exec(`UPDATE paperboat.billing_workspaces SET state='active' WHERE team_id=$1`, f.team)
	// Off: everybody stays, as an ordinary member.
	f.sync()
	st, err := f.s.StopSCIM(ctx, f.owner, f.team)
	if err != nil || st.Directory.Enabled || f.role(late) != "member" || f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND directory_user_id IS NOT NULL`, f.team) != 0 {
		t.Fatalf("off: %+v %v", st.Directory, err)
	}
	f.want(401, "GET", "/Users", "")
}

// Who was in the team before the provider listed them keeps their role until a mapped group gives one; from then on it is the groups'.
func TestPostgresSCIMKeepsTheRolePeopleHad(t *testing.T) {
	store := testStore(t)
	f := newSCIMFixture(t, store, "roles")
	before := map[string]string{}
	ids := map[string]string{}
	for _, role := range []string{"admin", "billing", "auditor", "member"} {
		account := "scim_" + role + "_" + f.x
		f.person(account, role+"@"+f.domain)
		f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,$3,true)`, f.team, account, role)
		before[account], ids[role] = role, f.user(role+"@"+f.domain)
	}
	kept := func(when string) {
		t.Helper()
		for account, role := range before {
			if got := f.role(account); got != role {
				t.Fatalf("%s: %s is %q, was %q", when, account, got, role)
			}
		}
	}
	f.sync()
	kept("first linked")
	if n := f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active AND directory_user_id IS NOT NULL`, f.team); n != 4 {
		t.Fatalf("%d are linked", n)
	}
	f.want(200, "PATCH", "/Users/"+ids["admin"], patch(`{"op":"replace","value":{"displayName":"A"}}`))
	f.sync()
	kept("synced again")

	// A role that no group gives is changed by hand, by the same people as anybody's.
	people := teams.NewService(store)
	set := func(actor, account, role string) error {
		t.Helper()
		current, err := people.Get(context.Background(), actor, f.team)
		if err != nil {
			t.Fatal(err)
		}
		_, err = people.Mutate(context.Background(), actor, f.team, teams.MutationRequest{OperationID: fmt.Sprint("op_role_", time.Now().UnixNano()), ExpectedGeneration: current.Generation, Action: "role", AccountID: account, Role: role})
		return err
	}
	byGroup := func(account string) bool {
		t.Helper()
		page, err := people.Members(context.Background(), f.owner, f.team, "", true, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(page.Items, func(m teams.Member) bool { return m.AccountID == account })
		if at < 0 || !page.Items[at].DirectoryManaged {
			t.Fatalf("%s is not listed as the directory's", account)
		}
		return page.Items[at].DirectoryRole
	}
	hand := "scim_member_" + f.x
	if err := set("scim_admin_"+f.x, hand, "admin"); !errors.Is(err, teams.ErrForbidden) {
		t.Fatalf("an admin makes an admin: %v", err)
	}
	if err := set(f.owner, hand, "auditor"); err != nil || byGroup(hand) {
		t.Fatalf("a role given by hand: %v", err)
	}
	before[hand] = "auditor"
	if err := set(f.owner, "scim_admin_"+f.x, "member"); err != nil {
		t.Fatalf("a kept admin made a member: %v", err)
	}
	if err := set(f.owner, "scim_admin_"+f.x, "admin"); err != nil {
		t.Fatal(err)
	}
	f.want(200, "PATCH", "/Users/"+ids["member"], patch(`{"op":"replace","value":{"displayName":"M"}}`))
	f.sync()
	kept("after changes by hand")

	member := func(op, id string) string {
		return patch(`{"op":"` + op + `","path":"members","value":[{"value":"` + id + `"}]}`)
	}
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Auditors"}`)["id"].(string)
	f.maps(group, "auditor")
	f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) VALUES($1,$2,'cy@else.test',$3,now()+interval '1 day','member')`, "inv_admin_"+f.x, f.team, "scim_admin_"+f.x)
	f.want(204, "PATCH", "/Groups/"+group, member("add", ids["admin"]))
	f.sync()
	admin := "scim_admin_" + f.x
	if f.role(admin) != "auditor" || f.role("scim_billing_"+f.x) != "billing" {
		t.Fatalf("a group names one of them: %q, the other %q", f.role(admin), f.role("scim_billing_"+f.x))
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_invitations WHERE invitation_id=$1 AND cancelled_at IS NULL`, "inv_admin_"+f.x); n != 0 {
		t.Fatal("an invitation of somebody who may invite nobody any more is open")
	}
	if err := set(f.owner, admin, "admin"); !errors.Is(err, teams.ErrDirectoryManaged) || !byGroup(admin) {
		t.Fatalf("a role that a group gives, by hand: %v", err)
	}
	f.want(204, "PATCH", "/Groups/"+group, member("remove", ids["admin"]))
	if f.sync(); f.role(admin) != "member" {
		t.Fatalf("out of the group: %q", f.role(admin))
	}
	// A role that a group's invitation gave is no role they had.
	ann := "scim_ann_" + f.x
	f.person(ann, "ann@elsewhere"+f.x+".test")
	annID := f.user("ann@elsewhere" + f.x + ".test")
	f.want(204, "PATCH", "/Groups/"+group, member("add", annID))
	f.sync()
	if _, err := people.Accept(context.Background(), ann, f.invitation(annID), teams.AcceptRequest{OperationID: "op_ann_" + f.x}); err != nil {
		t.Fatal(err)
	}
	f.want(204, "PATCH", "/Groups/"+group, member("remove", annID))
	if f.sync(); f.role(ann) != "member" {
		t.Fatalf("invited by a group, out of it before the link: %q", f.role(ann))
	}
}

// Turning somebody off ends the invitations of their address to this team, however they were written; a later one counts.
func TestPostgresTurningOffEndsInvitations(t *testing.T) {
	store := testStore(t)
	f, other := newSCIMFixture(t, store, "ends"), newSCIMFixture(t, store, "ends2")
	people := teams.NewService(store)
	invite := func(at *scimFixture, id, email, account string) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,recipient_account,created_by,expires_at,role) VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),$5,now()+interval '1 day','member')`, id+f.x, at.team, email, account, at.owner)
	}
	open := func(id string) bool {
		t.Helper()
		return f.count(`SELECT count(*) FROM paperboat.team_invitations WHERE invitation_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL`, id+f.x) == 1
	}
	ann, bob := "scim_ann_"+f.x, "scim_bob_"+f.x
	f.person(ann, "ann@"+f.domain)
	f.person(bob, "bob@"+f.domain)
	annID, bobID := f.user("ann@"+f.domain), f.user("bob@"+f.domain)
	invite(f, "mail_", "ann@"+f.domain, "")
	invite(f, "account_", "", bob)
	invite(f, "somebody_", "cy@"+f.domain, "")
	invite(other, "elsewhere_", "ann@"+f.domain, "")
	f.want(200, "PATCH", "/Users/"+annID, patch(`{"op":"replace","value":{"active":false}}`))
	if open("mail_") || !open("account_") || !open("somebody_") || !open("elsewhere_") {
		t.Fatal("ann off: only her invitation to this team ends")
	}
	f.want(204, "DELETE", "/Users/"+bobID, "")
	if open("account_") || !open("somebody_") {
		t.Fatal("bob deleted: only his invitation ends")
	}
	if n := f.count(`SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='invitation.cancelled' AND actor_type='directory'`, f.team); n != 2 {
		t.Fatalf("%d entries in the log", n)
	}

	// Written afterwards: a new decision, which neither the provider's repeated word nor the sync takes back.
	invite(f, "again_", "ann@"+f.domain, "")
	f.want(200, "PATCH", "/Users/"+annID, patch(`{"op":"replace","value":{"active":false}}`))
	f.sync()
	if !open("again_") {
		t.Fatal("a later invitation was ended")
	}
	if _, err := people.Accept(context.Background(), ann, "again_"+f.x, teams.AcceptRequest{OperationID: "op_again_" + f.x}); err != nil {
		t.Fatal(err)
	}
	if f.sync(); f.role(ann) != "member" {
		t.Fatalf("invited after she was turned off: %q", f.role(ann))
	}
}

// An owner whom the company turned off stays, until somebody else owns the team.
func TestPostgresAFormerOwnerTurnedOffLeaves(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	f := newSCIMFixture(t, store, "former")
	people := teams.NewService(store)
	next, guest := "scim_next_"+f.x, "scim_guest_"+f.x
	for _, who := range []string{next, guest} {
		f.person(who, who+"@"+f.domain)
		f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, who)
	}
	f.want(200, "PATCH", "/Users/"+f.user("owner@"+f.domain), patch(`{"op":"replace","value":{"active":false}}`))
	// Turned off before an admin invited them after all: not touched by the transfer.
	f.exec(`INSERT INTO paperboat.team_scim_users(team_id,id,user_name,email,active,attributes) VALUES($1,'scu_guest','guest',$2,false,'{}')`, f.team, strings.ToLower(guest+"@"+f.domain))
	if f.sync(); f.role(f.owner) == "" {
		t.Fatal("the owner was taken out")
	}
	current, err := people.Get(ctx, f.owner, f.team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = people.Mutate(ctx, f.owner, f.team, teams.MutationRequest{OperationID: "op_transfer_" + f.x, ExpectedGeneration: current.Generation, Action: "transfer", AccountID: next, Confirmation: f.team}); err != nil {
		t.Fatal(err)
	}
	if f.sync(); f.role(f.owner) != "" || f.role(next) == "" || f.role(guest) == "" {
		t.Fatalf("after the transfer: former %q, new %q, guest %q", f.role(f.owner), f.role(next), f.role(guest))
	}
}

// What a sync that is under way finds is decided in the transaction that removes: whoever the provider lists again meanwhile, also
// under a new id, keeps what they made for the team, and whoever comes back by an admin's invitation stays.
func TestPostgresSCIMListedAgainOrInvitedDuringARemoval(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "again")
	ctx := context.Background()
	same, anew, hand := "scim_same_"+f.x, "scim_anew_"+f.x, "scim_hand_"+f.x
	ids := map[string]string{}
	for _, who := range []string{same, anew, hand} {
		f.connected(who, who+"@"+f.domain)
		ids[who] = f.user(who + "@" + f.domain)
	}
	f.sync()
	for _, who := range []string{same, anew} {
		f.exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,team_id,name,source,canonical,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,$3,$2,'','{"expires":"90d"}',sha256(convert_to($1,'UTF8')),now()+interval '1 day')`, "recipe_"+who, who, f.team)
	}
	people := teams.NewService(f.store)
	generation := uint64(f.count(`SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team))
	if _, err := people.Mutate(ctx, hand, f.team, teams.MutationRequest{OperationID: "op_leave_" + f.x, ExpectedGeneration: generation, Action: "leave"}); err != nil {
		t.Fatal(err)
	}

	// The sync has read whom to remove and waits for the team's lock, while the provider lists them again.
	f.exec(`UPDATE paperboat.team_scim_users SET active=false WHERE team_id=$1 AND id=$2`, f.team, ids[same])
	lock, err := f.store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	if _, err = lock.Exec(fmt.Sprintf(`LOCK TABLE paperboat.team_write_fence_%02d IN EXCLUSIVE MODE`, db.TeamWriteFenceBucket(f.team))); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.s.departSCIM(ctx, f.team) }()
	for deadline := time.Now().Add(10 * time.Second); f.count(`SELECT count(*) FROM pg_locks WHERE NOT granted AND relation=$1::regclass`, fmt.Sprintf("paperboat.team_write_fence_%02d", db.TeamWriteFenceBucket(f.team))) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the removal never waited for the team's lock")
		}
	}
	if _, err = lock.Exec(`UPDATE paperboat.team_scim_users SET active=true WHERE team_id=$1 AND id=$2`, f.team, ids[same]); err != nil {
		t.Fatal(err)
	}
	if err = errors.Join(lock.Commit(), <-done); err != nil {
		t.Fatal(err)
	}

	// Deleted and made again at the provider, read in one go: another id for the same person.
	f.exec(`UPDATE paperboat.team_scim_users SET id='scu_new_'||id WHERE team_id=$1 AND id=$2`, f.team, ids[anew])

	// Gone at the provider, but an admin invited them, and they accept before the sync comes to them.
	f.exec(`DELETE FROM paperboat.team_scim_users WHERE team_id=$1 AND id=$2`, f.team, ids[hand])
	f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_account,created_by,expires_at,role) VALUES($1,$2,$3,$4,now()+interval '1 day','member')`, "inv_"+hand, f.team, hand, f.owner)
	if _, err = people.Accept(ctx, hand, "inv_"+hand, teams.AcceptRequest{OperationID: "op_accept_" + f.x}); err != nil {
		t.Fatal(err)
	}
	f.sync()
	f.sync()
	for _, who := range []string{same, anew, hand} {
		if f.role(who) != "member" {
			t.Errorf("%s is no member any more", who)
		}
	}
	if n := f.count(`SELECT count(*) FROM paperboat.recipes WHERE team_id=$1 AND revoked_at IS NULL`, f.team); n != 2 {
		t.Errorf("%d of 2 recipes are left", n)
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND directory_user_id=$3`, f.team, anew, "scu_new_"+ids[anew]); n != 1 {
		t.Error("the person listed anew is not linked to the new entry")
	}
}

// Thousands of people go in in batches, one page at a time comes out, and somebody whose removal has to wait keeps nobody else in.
func TestPostgresSCIMManyPeople(t *testing.T) {
	store := testStore(t)
	f := newSCIMFixture(t, store, "many")
	const n = 1200
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) SELECT 'many_'||$1||'_'||i,'many_'||$1||'_'||i,'p'||i||'@'||$2,'active',true FROM generate_series(1,$3::int) i`, f.x, f.domain, n)
	f.exec(`INSERT INTO paperboat.team_company_identities(team_id,issuer,subject,account_id,email,work) SELECT $1,$2,i::text,'many_'||$3||'_'||i,'p'||i||'@'||$4,false FROM generate_series(1,$5::int) i`, f.team, f.issuer(), f.x, f.domain, n)
	f.exec(`INSERT INTO paperboat.team_scim_users(team_id,id,user_name,email,active,attributes) SELECT $1,'scu_'||i,'p'||i||'@'||$2,'p'||i||'@'||$2,true,jsonb_build_object('userName','p'||i||'@'||$2,'active',true) FROM generate_series(1,$3::int) i`, f.team, f.domain, n)
	f.exec(`UPDATE paperboat.team_scim SET revision=revision+1 WHERE team_id=$1`, f.team)
	started := time.Now()
	f.sync()
	t.Logf("%d people joined in %s", n, time.Since(started))
	if got := f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active AND directory_user_id IS NOT NULL`, f.team); got != n {
		t.Fatalf("%d of %d joined", got, n)
	}
	seen := map[string]bool{}
	for start := 1; start <= n; start += 100 {
		out := f.want(200, "GET", fmt.Sprintf("/Users?startIndex=%d&count=500", start), "")
		if out["totalResults"] != float64(n) || len(out["Resources"].([]any)) != 100 {
			t.Fatalf("page at %d: %v of %v", start, len(out["Resources"].([]any)), out["totalResults"])
		}
		for _, u := range out["Resources"].([]any) {
			seen[u.(map[string]any)["id"].(string)] = true
		}
	}
	if len(seen) != n {
		t.Fatalf("the pages showed %d of %d people", len(seen), n)
	}
	first, waits := "many_"+f.x+"_1", "many_"+f.x+"_2"
	busy, err := store.SQL().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Rollback() }()
	if _, err = busy.Exec(`SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 FOR UPDATE`, f.team, waits); err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM paperboat.team_scim_users WHERE team_id=$1 AND id IN ('scu_1','scu_2')`, f.team)
	done := make(chan error, 1)
	go func() { done <- f.s.departSCIM(context.Background(), f.team) }()
	for deadline := time.Now().Add(10 * time.Second); f.role(first) != ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("one removal that waits keeps everybody in the team")
		}
	}
	_ = busy.Rollback()
	if err = <-done; err != nil || f.role(waits) != "" {
		t.Fatalf("after the wait: %q %v", f.role(waits), err)
	}
}
