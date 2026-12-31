package teamidentity

import (
	"context"
	"fmt"
	"net/url"
	"testing"
)

func (f *scimFixture) maps(group, role string) {
	f.t.Helper()
	if _, err := f.s.UpdateDirectory(context.Background(), f.owner, f.team, DirectorySettings{GroupRoles: map[string]string{group: role}}); err != nil {
		f.t.Fatal(err)
	}
	f.sync()
}

// The bodies of https://developers.onelogin.com/docs/scim/implement-scim-api, which are older than SCIM 2.0.
func TestPostgresSCIMOneLogin(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "onelogin")
	const user = `{"schemas":["urn:scim:schemas:core:1.0"],"externalId":"","userName":%q,"nickName":"Bibi2","name":{"givenName":"Justin","familyName":"Bibinka"},"displayName":"jbibinka",
	 "profileUrl":"https://example.app.com/team/justin","title":"Director of Sanging","timezone":"Pacific Standard Time","active":%t,"emails":%s,
	 "photos":[{"value":"https://images.example.test/a.jpg","type":"photo"}],"groups":[]}`
	email := "justin@" + f.domain
	justin := "scim_justin_" + f.x
	f.connected(justin, email)
	// The connection test: somebody who is not there.
	if out := f.want(200, "GET", "/Users?filter=userName%20eq%20%22nobody%22", ""); out["totalResults"] != float64(0) {
		t.Fatalf("the connection test: %v", out)
	}
	list, one := `[{"value":"`+email+`","primary":true}]`, `{"value":"`+email+`","type":"work","primary":true}`
	id := f.want(201, "POST", "/Users", fmt.Sprintf(user, "jbibinka", true, list))["id"].(string)
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:scim:schemas:core:1.0"],"displayName":"Contractors","members":[]}`)["id"].(string)
	f.maps(group, "auditor")
	if got := f.role(justin); got != "member" {
		t.Fatalf("role %q before the group", got)
	}
	f.want(204, "PATCH", "/Groups/"+group, `{"schemas":["urn:scim:schemas:core:1.0"],"members":[{"value":"`+id+`"}]}`)
	f.sync()
	if got := f.role(justin); got != "auditor" {
		t.Fatalf("role %q in the group", got)
	}
	f.want(204, "PATCH", "/Groups/"+group, `{"schemas":["urn:scim:schemas:core:1.0"],"members":[{"value":"`+id+`","operation":"remove"}]}`)
	f.sync()
	if got := f.role(justin); got != "member" {
		t.Fatalf("role %q out of the group", got)
	}
	f.want(400, "PATCH", "/Groups/"+group, `{"schemas":["urn:scim:schemas:core:1.0"],"members":[{"value":"`+id+`","operation":"swap"}]}`)
	// The template of the enterprise app has one address as an object. Suspended is the whole user again, not active.
	f.want(200, "PUT", "/Users/"+id, fmt.Sprintf(user, "jbibinka", true, one))
	if n := f.count(`SELECT count(*) FROM paperboat.team_scim_users WHERE team_id=$1 AND email=$2`, f.team, email); n != 1 {
		t.Fatal("the address in an object was lost")
	}
	f.want(200, "PUT", "/Users/"+id, fmt.Sprintf(user, "jbibinka", false, one))
	if got := f.role(justin); got != "" {
		t.Fatalf("suspended, still %q", got)
	}
}

// What authentik's SCIM provider sends (authentik/providers/scim/clients in its source).
func TestPostgresSCIMAuthentik(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "authentik")
	email := "mia@" + f.domain
	mia := "scim_mia_" + f.x
	f.connected(mia, email)
	f.want(200, "GET", "/ServiceProviderConfig", "")
	user := func(id string) string {
		return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],` + id + `"userName":"mia","name":{"formatted":"Mia Lang","givenName":"Mia","familyName":"Lang"},"displayName":"Mia Lang",
	 "active":true,"emails":[{"value":"` + email + `","type":"other","primary":true}],"externalId":"5f0c"}`
	}
	id := f.want(201, "POST", "/Users", user(""))["id"].(string)
	f.want(409, "POST", "/Users", user("")) // it then looks the user up and goes on with them
	if out := f.want(200, "GET", "/Users?filter=userName%20eq%20%22mia%22", ""); out["totalResults"] != float64(1) {
		t.Fatalf("lookup: %v", out)
	}
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"ops","externalId":"8d1e"}`)["id"].(string)
	f.maps(group, "admin")
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"replace","value":{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"operations","externalId":"8d1e"}}`))
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"add","path":"members","value":[{"value":"`+id+`"}]}`))
	f.sync()
	if got := f.role(mia); got != "admin" {
		t.Fatalf("role %q in the group", got)
	}
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"remove","path":"members[value eq \"`+id+`\"]"}`))
	f.want(200, "PUT", "/Users/"+id, user(`"id":"`+id+`",`))
	f.sync()
	if got := f.role(mia); got != "member" {
		t.Fatalf("role %q out of the group", got)
	}
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"replace","path":"active","value":false}`))
	if got := f.role(mia); got != "" {
		t.Fatalf("suspended, still %q", got)
	}
	f.want(204, "DELETE", "/Users/"+id, "")
}

// JumpCloud publishes no bodies, only the order of its requests: https://jumpcloud.com/support/provision-and-manage-users-and-groups-in-apps-using-custom-scim-identity-management-integration
// (the connection test, a test person and a test group at activation, then the search by address and by name). It does not say
// whether it changes with PUT or PATCH, so both are sent; the bodies are the standard's own.
func TestPostgresSCIMJumpCloudOrder(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "jumpcloud")
	f.want(200, "GET", "/Users", "")
	email := "activation@" + f.domain
	user := func(family string) string {
		return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"],"userName":"` + email + `","name":{"givenName":"Test","familyName":"` + family + `"},"displayName":"Test","active":true,
	 "emails":[{"value":"` + email + `","type":"work","primary":true}],"title":"Tester","userType":"x","locale":"en","preferredLanguage":"en","addresses":[],"phoneNumbers":[],"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User":{"department":"QA","employeeNumber":"1"}}`
	}
	id := f.want(201, "POST", "/Users", user("One"))["id"].(string)
	f.want(200, "GET", "/Users/"+id, "")
	if out := f.want(200, "PUT", "/Users/"+id, user("Two")); out["name"].(map[string]any)["familyName"] != "Two" {
		t.Fatalf("changed: %v", out)
	}
	for _, query := range []string{`emails eq "` + email + `"`, `emails.value eq "` + email + `"`, `userName eq "` + email + `"`} {
		if out := f.want(200, "GET", "/Users?filter="+url.QueryEscape(query), ""); out["totalResults"] != 1.0 {
			t.Fatalf("%s: %v", query, out)
		}
	}
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Activation","members":[{"value":"`+id+`"}]}`)["id"].(string)
	f.want(200, "GET", "/Groups/"+group, "")
	f.want(200, "PUT", "/Groups/"+group, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Activated","members":[]}`)
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"add","path":"members","value":[{"value":"`+id+`"}]}`))
	f.want(204, "DELETE", "/Groups/"+group, "")
	f.want(204, "DELETE", "/Users/"+id, "")
	f.want(404, "GET", "/Users/"+id, "")
	f.want(201, "POST", "/Users", user("Again")) // activated a second time
}

// A provider can hold somebody twice, under two user names with one address: they take one seat and get the higher role.
func TestPostgresSCIMSomebodyListedTwice(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "twice")
	email := "ann@" + f.domain
	f.connected("ann"+f.x, email)
	f.want(201, "POST", "/Users", fmt.Sprintf(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"ann-a","emails":[{"value":%q}],"active":true}`, email))
	second := f.want(201, "POST", "/Users", fmt.Sprintf(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"ann-b","emails":[{"value":%q}],"active":true}`, email))["id"].(string)
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Auditors","members":[{"value":"`+second+`"}]}`)["id"].(string)
	before := len(f.seats.calls)
	f.maps(group, "auditor")
	f.sync()
	if f.role("ann"+f.x) != "auditor" || f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active`, f.team) != 2 {
		t.Fatalf("ann is %q", f.role("ann"+f.x))
	}
	if asked := f.seats.calls[before:]; len(asked) != 1 || asked[0] != 2 {
		t.Fatalf("seats asked for: %v", asked)
	}
	// A name that a group expects goes again in any spelling.
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"add","path":"members","value":[{"value":"Later@`+f.domain+`"}]}`))
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"remove","path":"members[value eq \"later@`+f.domain+`\"]"}`))
	if n := f.count(`SELECT count(*) FROM paperboat.team_scim_expected WHERE team_id=$1`, f.team); n != 0 {
		t.Fatalf("%d still expected", n)
	}
}
