package teamidentity

import (
	"context"
	"fmt"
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
	f.person(justin, email)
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
	f.person(mia, email)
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
