package teamidentity

import (
	"context"
	"errors"
	"testing"
)

// Only the owner makes admins, by a group as by hand; and an admin gets no way to fill a group that makes admins.
func TestPostgresOnlyTheOwnerMapsAGroupToAdmin(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "ownergroup")
	ctx := context.Background()
	admin, boss := "scim_admin_"+f.x, "boss"+f.x
	f.person(admin, "admin@"+f.domain)
	f.connected(boss, "boss@"+f.domain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, admin)
	bossID := f.user("boss@" + f.domain)
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"IT","members":[{"value":"`+bossID+`"}]}`)["id"].(string)
	as := func(account, role string) error {
		_, err := f.s.UpdateDirectory(ctx, account, f.team, DirectorySettings{GroupRoles: map[string]string{group: role}})
		return err
	}
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrAdminGroup) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	refused("an admin maps to Admin", as(admin, "admin"))
	if err := as(admin, "auditor"); err != nil {
		t.Fatal(err)
	}
	if err := as(f.owner, "admin"); err != nil {
		t.Fatal(err)
	}
	refused("an admin changes it", as(admin, "member"))
	refused("an admin removes it", as(admin, ""))
	if err := as(admin, "admin"); err != nil { // the whole form sent again changes nothing
		t.Fatal(err)
	}
	for account, may := range map[string]bool{f.owner: true, admin: false} {
		if st, err := f.s.Status(ctx, account, f.team); err != nil || st.CanMapAdmins != may || !st.CanManage {
			t.Fatalf("%s: %+v %v", account, st, err)
		}
	}
	_, err := f.s.CreateSCIMToken(ctx, admin, f.team)
	refused("an admin takes a token that fills the group", err)
	if f.sync(); f.role(boss) != "admin" {
		t.Fatalf("boss is %q", f.role(boss))
	}

	// Who made the token in use is named while they are not the owner.
	made := func(account string) []string {
		t.Helper()
		st, err := f.s.Status(ctx, account, f.team)
		if err != nil {
			t.Fatal(err)
		}
		return st.Directory.OthersMade
	}
	if names := made(f.owner); len(names) != 0 {
		t.Fatalf("the owner's own token: %v", names)
	}

	// Another owner: whom the group made an admin stays one, and still follows the group.
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.team, admin)
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"replace","path":"displayName","value":"IT staff"}`))
	if f.sync(); f.role(boss) != "admin" {
		t.Fatalf("boss is %q after the owner changed", f.role(boss))
	}
	if names := made(admin); len(names) != 1 || names[0] != "owner@"+f.domain {
		t.Fatalf("the token of the owner before: %v", names)
	}
	refused("the owner of before", as(f.owner, "member"))
	if _, err = f.s.CreateSCIMToken(ctx, admin, f.team); err != nil {
		t.Fatalf("the new owner: %v", err)
	}

	// Turned off and on again by an admin, the new connection has no group that makes admins.
	if _, err = f.s.StopSCIM(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.CreateSCIMToken(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_directory_group_roles WHERE team_id=$1`, f.team); n != 0 {
		t.Fatalf("%d roles of the connection before", n)
	}
}

func TestPostgresOnlyTheOwnerReplacesAGoogleKeyThatMakesAdmins(t *testing.T) {
	f, _ := googleFixture(t)
	ctx := context.Background()
	admin := "scim_admin_" + f.x
	f.person(admin, "admin@"+f.domain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, admin)
	key := googleKeyFile(t)
	if _, err := f.s.StopSCIM(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	for range 2 { // connected, and another key while no group makes admins
		if _, err := f.s.SaveGoogle(ctx, admin, f.team, key); err != nil {
			t.Fatal(err)
		}
	}
	f.read()
	if _, err := f.s.UpdateDirectory(ctx, f.owner, f.team, DirectorySettings{GroupRoles: map[string]string{"ggl_g1": "admin"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SaveGoogle(ctx, admin, f.team, key); !errors.Is(err, ErrAdminGroup) {
		t.Fatalf("an admin's key: %v", err)
	}
	if st, err := f.s.Status(ctx, f.owner, f.team); err != nil || len(st.Directory.OthersMade) != 1 || st.Directory.OthersMade[0] != "admin@"+f.domain {
		t.Fatalf("who saved the key: %v %v", st.Directory.OthersMade, err)
	}
	if st, err := f.s.SaveGoogle(ctx, f.owner, f.team, key); err != nil || len(st.Directory.OthersMade) != 0 {
		t.Fatalf("the owner's key: %v %v", st.Directory.OthersMade, err)
	}
}

func TestPostgresOnlyTheOwnerReplacesAProviderWhoseGroupsMakeAdmins(t *testing.T) {
	c := newCompany(t).live()
	admin := "company_admin_" + c.x
	c.account(admin, "other-admin@"+c.domain, true)
	c.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, c.team, admin)
	other := c.settings()
	other.ClientID = "another client"
	if _, err := c.SaveOIDC(c.ctx, admin, c.team, other); err != nil { // no group makes admins yet
		t.Fatal(err)
	}
	c.maps(map[string]string{"IT": "admin"})
	_, err := c.SaveOIDC(c.ctx, admin, c.team, other)
	c.refused("an admin's own registration", ErrAdminGroup, err)
	// What the admin saved before the owner mapped the group does not go live by the admin either.
	c.person("admin", "other-admin@"+c.domain)
	c.issuer.Claims["aud"] = other.ClientID
	address, browser, err := c.StartTest(c.ctx, admin, c.team)
	if err = c.travel(address, browser, err); err != nil {
		t.Fatal(err)
	}
	_, err = c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, admin)
	c.refused("the admin's test", ErrAdminGroup, err)
	c.is(true, "the provider in use", `SELECT client_id='client' FROM paperboat.team_oidc_providers WHERE team_id=$1 AND live`, c.team)
	// The same registration with a new secret is no other provider.
	if _, err = c.SaveOIDC(c.ctx, admin, c.team, c.settings()); err != nil {
		t.Fatalf("a new secret: %v", err)
	}
	if _, err = c.SaveOIDC(c.ctx, c.owner, c.team, other); err != nil {
		t.Fatalf("the owner: %v", err)
	}
	// Removed and set up again, it starts without the roles.
	for range 2 { // what waits, then the provider itself
		if _, err = c.RemoveOIDC(c.ctx, admin, c.team); err != nil {
			t.Fatal(err)
		}
	}
	c.is(false, "roles of the provider before", `SELECT EXISTS(SELECT 1 FROM paperboat.team_directory_group_roles WHERE team_id=$1)`, c.team)
}
