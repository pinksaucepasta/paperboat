package teamidentity

import (
	"errors"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// comes signs somebody in whose provider sends these groups (nil: no groups claim).
func (c *company) comes(who string, groups any) (string, error) {
	c.t.Helper()
	c.person("subject-"+who, who+c.x+"@"+c.domain)
	if groups != nil {
		c.issuer.Claims["groups"] = groups
	}
	out, err := c.signIn("")
	if err != nil {
		return "", err
	}
	if out.State != StateSignedIn || out.Session == nil {
		c.t.Fatalf("%s: %+v", who, out)
	}
	return out.Session.UserID, nil
}

func (c *company) in(who string, groups any) string {
	c.t.Helper()
	account, err := c.comes(who, groups)
	if err != nil {
		c.t.Fatalf("%s: %v", who, err)
	}
	return account
}

func (c *company) maps(roles map[string]string) {
	c.t.Helper()
	if _, err := c.UpdateDirectory(c.ctx, c.owner, c.team, DirectorySettings{GroupRoles: roles}); err != nil {
		c.t.Fatal(err)
	}
	if err := c.syncGroups(c.ctx); err != nil {
		c.t.Fatal(err)
	}
}

func (c *company) has(account, role string) {
	c.t.Helper()
	var got string
	if err := c.db.SQL().QueryRowContext(c.ctx, `SELECT coalesce((SELECT role FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active),'')`, c.team, account).Scan(&got); err != nil || got != role {
		c.t.Fatalf("%s has role %q (%v), want %q", account, got, err, role)
	}
}

func (c *company) logged(times int, action, account, reason string) {
	c.t.Helper()
	c.is(true, action+" of "+account, `SELECT count(*)=$5 FROM paperboat.audit_events WHERE resource_id=$1 AND event_type=$2 AND metadata->>'target_account'=$3 AND coalesce(metadata->>'reason','')=$4 AND actor_type='directory'`, c.team, action, account, reason, times)
}

// A mapped group at sign-in puts somebody into the team with its role; out of every group, they leave it, and come back.
func TestPostgresGroupsAtSignIn(t *testing.T) {
	c := newCompany(t).live()
	if _, err := c.comes("early", []string{"Engineering"}); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("a group nobody mapped: %v", err)
	}
	c.maps(map[string]string{"Engineering": "member", "IT": "admin", "Finance": "billing"})
	_, err := c.comes("sales", []string{"Sales"})
	c.refused("only in a group without a role", ErrNoAccess, err)
	c.is(false, "an account was made for them", `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE primary_email=$1)`, "sales"+c.x+"@"+c.domain)

	ada := c.in("ada", []string{"Engineering", "Sales"})
	c.has(ada, "member")
	c.logged(1, "directory.member_added", ada, "")
	c.in("ada", []string{"Finance", "IT", "Engineering"}) // the highest counts
	c.has(ada, "admin")
	c.in("ada", "Finance") // some providers send one group as text
	c.has(ada, "billing")

	// No claim means no group; the account and what is in it stay, and the group brings the person back.
	_, err = c.comes("ada", nil)
	c.refused("out of every group", ErrNoAccess, err)
	c.has(ada, "")
	c.logged(1, "directory.member_removed", ada, reasonNoGroup)
	c.is(true, "their account", `SELECT status='active' FROM paperboat.users WHERE id=$1`, ada)
	// Leaving ended what the company opens: she signs in to her account on the usual page first (auth.claimAccountTx).
	var first *AccountFirstError
	if _, err = c.comes("ada", []string{"IT"}); !errors.As(err, &first) {
		t.Fatalf("back in a group, signed out: %v", err)
	}
	c.exec(`UPDATE paperboat.users SET made_by_company=NULL,email_verified=true WHERE id=$1`, ada)
	if again, err := c.signIn(ada); err != nil || again.Session != nil && again.Session.UserID != ada {
		t.Fatalf("back in a group: %+v %v", again, err)
	}
	c.has(ada, "admin")

	// Groups that cannot be read change nothing, and the admins see it until a sign-in works again.
	bea := c.in("bea", []string{"IT"})
	c.person("subject-bea", "bea"+c.x+"@"+c.domain)
	c.issuer.Claims["_claim_names"] = map[string]string{"groups": "src1"}
	c.issuer.Claims["_claim_sources"] = map[string]any{"src1": map[string]string{"endpoint": "https://graph.example.test"}}
	if _, err = c.signIn(""); err != nil {
		t.Fatal(err)
	}
	c.has(bea, "admin")
	if st, err := c.Status(c.ctx, c.owner, c.team); err != nil || st.Directory.Error == "" {
		t.Fatalf("the admins do not see it: %+v %v", st.Directory, err)
	}
	c.in("bea", []string{"IT"})
	if st, err := c.Status(c.ctx, c.owner, c.team); err != nil || st.Directory.Error != "" || st.Directory.Source != SourceSignIn {
		t.Fatalf("after it works again: %+v %v", st.Directory, err)
	}

	// Whom an admin invited stays with the role the admin gave, whatever the groups say.
	c.invite("guest" + c.x + "@" + c.domain)
	guest := c.in("guest", nil)
	c.in("guest", []string{"IT"})
	c.in("guest", nil)
	c.has(guest, "member")
	c.in("guest", []string{"IT"})
	if page, err := teams.NewService(c.db).Members(c.ctx, c.owner, c.team, "", true, "", 100); err != nil || !slices.ContainsFunc(page.Items, func(m teams.Member) bool { return m.AccountID == guest && !m.DirectoryRole }) {
		t.Fatalf("the members with a guest in a mapped group: %+v %v", page.Items, err)
	}
	c.in("guest", nil)
	// Also one a group had put in, who left by themselves and was invited by hand later.
	people := teams.NewService(c.db)
	dan := c.in("dan", []string{"IT"})
	current, err := people.Get(c.ctx, dan, c.team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = people.Mutate(c.ctx, dan, c.team, teams.MutationRequest{OperationID: "op_dan_" + c.x, ExpectedGeneration: current.Generation, Action: "leave"}); err != nil {
		t.Fatal(err)
	}
	c.exec(`UPDATE paperboat.users SET made_by_company=NULL,email_verified=true WHERE id=$1`, dan)
	c.invite("dan" + c.x + "@" + c.domain)
	for _, groups := range [][]string{nil, {"IT"}, nil} {
		c.person("subject-dan", "dan"+c.x+"@"+c.domain)
		if groups != nil {
			c.issuer.Claims["groups"] = groups
		}
		if _, err = c.signIn(dan); err != nil {
			t.Fatalf("dan, invited again, in %v: %v", groups, err)
		}
		c.has(dan, "member")
	}
	// So does the owner.
	c.person("owner", "owner@"+c.domain)
	c.issuer.Claims["groups"] = []string{"Engineering"}
	if _, err = c.signIn(c.owner); err != nil {
		t.Fatal(err)
	}
	c.has(c.owner, "admin")
	c.person("owner", "owner@"+c.domain)
	if _, err = c.signIn(c.owner); err != nil {
		t.Fatal(err)
	}
	c.has(c.owner, "admin")
}

// A changed mapping reaches people without a new sign-in.
func TestPostgresGroupMappingChanges(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"Engineering": "member", "IT": "admin"})
	ada, bob := c.in("ada", []string{"Engineering"}), c.in("bob", []string{"IT", "Engineering"})
	c.maps(map[string]string{"Engineering": "auditor"})
	c.has(ada, "auditor")
	c.has(bob, "admin")
	c.maps(map[string]string{"Engineering": "", "IT": "billing"})
	c.has(ada, "")
	c.logged(1, "directory.member_removed", ada, reasonNoGroup)
	c.has(bob, "billing")
	c.maps(nil) // nothing changed: nothing happens
	c.logged(1, "directory.member_removed", ada, reasonNoGroup)

	// A team that takes everybody keeps people without a mapped group as ordinary members.
	jit := true
	if _, err := c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{JIT: &jit}); err != nil {
		t.Fatal(err)
	}
	c.in("bob", nil)
	c.has(bob, "member")
	// Their role is then the team's to give, until a mapped group names them.
	people := teams.NewService(c.db)
	current, err := people.Get(c.ctx, c.owner, c.team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = people.Mutate(c.ctx, c.owner, c.team, teams.MutationRequest{OperationID: "op_hand_" + c.x, ExpectedGeneration: current.Generation, Action: "role", AccountID: bob, Role: "auditor"}); err != nil {
		t.Fatal(err)
	}
	if err = c.syncGroups(c.ctx); err != nil {
		t.Fatal(err)
	}
	c.in("bob", nil)
	c.has(bob, "auditor")
	c.in("bob", []string{"IT"})
	c.has(bob, "billing")
	c.in("bob", nil)
	c.has(bob, "member")

	// With SCIM on, the groups at sign-in mean nothing, and nobody is lost by turning it on.
	if _, err := c.CreateSCIMToken(c.ctx, c.owner, c.team); err != nil {
		t.Fatal(err)
	}
	c.in("bob", []string{"IT"})
	if err := c.syncGroups(c.ctx); err != nil {
		t.Fatal(err)
	}
	c.has(bob, "member")
	if _, err := c.StopSCIM(c.ctx, c.owner, c.team); err != nil {
		t.Fatal(err)
	}
	c.has(bob, "member")

	// Without the provider nobody manages the people it brought: they stay.
	c.maps(map[string]string{"IT": "admin"})
	eve := c.in("eve", []string{"IT"})
	if _, err := c.RemoveOIDC(c.ctx, c.owner, c.team); err != nil {
		t.Fatal(err)
	}
	c.maps(nil)
	c.has(eve, "admin")
	c.is(true, "nobody manages them", `SELECT directory_user_id IS NULL FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, c.team, eve)
}

// The test sign-in shows what the provider really sends, before anybody depends on it.
func TestPostgresTestSignInShowsTheGroups(t *testing.T) {
	c := newCompany(t).live()
	for _, in := range []struct {
		groups any
		sent   bool
		names  []string
	}{{nil, false, []string{}}, {[]string{}, true, []string{}}, {[]string{"IT", "Engineering"}, true, []string{"Engineering", "IT"}}} {
		c.person("owner", "owner@"+c.domain)
		if in.groups != nil {
			c.issuer.Claims["groups"] = in.groups
		}
		out, err := c.test()
		if err != nil || out.Groups == nil || out.Groups.Sent != in.sent || !slices.Equal(out.Groups.Names, in.names) {
			t.Fatalf("%v: %+v %v", in.groups, out.Groups, err)
		}
		st, err := c.Status(c.ctx, c.owner, c.team)
		if err != nil || st.Directory.Tested == nil || st.Directory.Tested.Sent != in.sent || !slices.Equal(st.Directory.Tested.Names, in.names) {
			t.Fatalf("status after %v: %+v %v", in.groups, st.Directory.Tested, err)
		}
	}
	// A group can be mapped before anybody is in it, and one the test brought is offered.
	c.maps(map[string]string{"Later": "auditor"})
	st, err := c.Status(c.ctx, c.owner, c.team)
	if err != nil || len(st.Directory.Groups) != 3 || st.Directory.Groups[0].Name != "Later" || st.Directory.Groups[0].Role != "auditor" || st.Directory.Groups[1].Name != "Engineering" {
		t.Fatalf("groups: %+v %v", st.Directory.Groups, err)
	}
	_, err = c.UpdateDirectory(c.ctx, c.owner, c.team, DirectorySettings{GroupRoles: map[string]string{"IT": "owner"}})
	c.refused("a role nobody can give", ErrInvalid, err)

	// The provider's user information has them where the ID token does not.
	c.issuer.UserInfo = c.issuer.URL + "/userinfo"
	c.issuer.Info = map[string]any{"sub": "owner", "groups": []string{"Info"}}
	c.company.OIDC = &oidclogin.Client{HTTP: c.issuer.Client(), Key: companyKey} // reads the discovery document anew
	c.person("owner", "owner@"+c.domain)
	if out, err := c.test(); err != nil || !slices.Equal(out.Groups.Names, []string{"Info"}) {
		t.Fatalf("user information: %+v %v", out.Groups, err)
	}
	c.issuer.Info["sub"] = "somebody else"
	if out, err := c.test(); err != nil || out.Groups.Sent {
		t.Fatalf("another person's user information: %+v %v", out.Groups, err)
	}

	// Google sends no groups: nothing is shown, and nothing can be mapped.
	c.exec(`UPDATE paperboat.team_oidc_providers SET kind='google' WHERE team_id=$1`, c.team)
	if st, err = c.Status(c.ctx, c.owner, c.team); err != nil || st.Directory.Source != "" || st.Directory.Tested != nil {
		t.Fatalf("Google: %+v %v", st.Directory, err)
	}
	_, err = c.UpdateDirectory(c.ctx, c.owner, c.team, DirectorySettings{GroupRoles: map[string]string{"IT": "admin"}})
	c.refused("mapping a group with Google", ErrInvalid, err)
}
