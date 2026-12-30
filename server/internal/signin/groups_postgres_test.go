package signin

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

type groupsAt struct {
	*Service
	t      *testing.T
	ctx    context.Context
	issuer *oidclogintest.Issuer
	p      Provider
	owner  string
}

func newGroups(t *testing.T, registrations bool) *groupsAt {
	s, ctx := testService(t)
	g := &groupsAt{Service: s, t: t, ctx: ctx, issuer: oidclogintest.New(t)}
	g.p = s.provider(t, ctx, g.issuer, true, registrations)
	s.set(t, func(*signinrules.Rules) {})
	g.owner, _ = s.account(t, ctx)
	return g
}

func (g *groupsAt) team(name string) string {
	g.t.Helper()
	team := name + "-" + g.p.ID
	if _, err := g.Teams.Create(g.ctx, g.owner, teams.CreateRequest{TeamID: team, Name: name, OperationID: "create-" + team}); err != nil {
		g.t.Fatal(err)
	}
	return team
}

func (g *groupsAt) maps(groups ...GroupRole) {
	g.t.Helper()
	if _, err := g.SaveGroups(g.ctx, "operator_test", g.p.ID, groups); err != nil {
		g.t.Fatal(err)
	}
	if err := g.SyncGroups(g.ctx); err != nil {
		g.t.Fatal(err)
	}
}

// comes signs somebody in whose provider sends these groups (nil: no groups claim).
func (g *groupsAt) comes(email string, groups any) (string, error) {
	g.t.Helper()
	g.issuer.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
	if groups != nil {
		g.issuer.Claims["groups"] = groups
	}
	state, browser := g.trip(g.t, g.ctx, g.issuer, g.p.ID, PurposeSignIn, "")
	out, err := g.FinishProvider(g.ctx, g.p.ID, "code", state, browser, "")
	if err != nil {
		return "", err
	}
	return out.Session.UserID, nil
}

func (g *groupsAt) in(email string, groups any) string {
	g.t.Helper()
	account, err := g.comes(email, groups)
	if err != nil {
		g.t.Fatal(err)
	}
	return account
}

func (g *groupsAt) has(team, account, role string) {
	g.t.Helper()
	var got string
	if err := g.Store.Pool().QueryRow(g.ctx, `SELECT coalesce((SELECT role FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active),'')`, team, account).Scan(&got); err != nil || got != role {
		g.t.Fatalf("%s has role %q in %s (%v), want %q", account, got, team, err, role)
	}
}

func TestGroupsGiveTeamsAndRoles(t *testing.T) {
	g := newGroups(t, false)
	eng, ops := g.team("eng"), g.team("ops")
	ada := address("ada")
	if _, err := g.comes(ada, []string{"Engineering"}); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("a group nobody mapped lets nobody in: %v", err)
	}
	g.maps(GroupRole{"Engineering", eng, "member"}, GroupRole{"Admins", eng, "admin"}, GroupRole{"Admins", ops, "auditor"})
	if _, err := g.comes(ada, []string{"Sales"}); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("a group without a team lets nobody in: %v", err)
	}
	id := g.in(ada, []string{"Engineering"})
	g.has(eng, id, "member")
	g.has(ops, id, "")
	g.in(ada, []string{"Engineering", "Admins"})
	g.has(eng, id, "admin")
	g.has(ops, id, "auditor")

	// Out of every group: out of the teams, still an account here, and back again with the group.
	g.in(ada, nil)
	g.has(eng, id, "")
	g.has(ops, id, "")
	if n := g.count(t, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='directory.member_removed' AND metadata->>'target_account'=$1 AND metadata->>'reason'=$2`, id, teams.ReasonNoGroup); n != 2 {
		t.Fatalf("%d removals in the logs, want 2", n)
	}
	g.in(ada, []string{"Admins"})
	g.has(ops, id, "auditor")

	// Groups that cannot be read change nothing, and the admin sees it.
	g.issuer.Claims = map[string]any{"sub": "subject-" + ada, "email": ada, "email_verified": true, "hasgroups": true}
	state, browser := g.trip(t, g.ctx, g.issuer, g.p.ID, PurposeSignIn, "")
	if _, err := g.FinishProvider(g.ctx, g.p.ID, "code", state, browser, ""); err != nil {
		t.Fatal(err)
	}
	g.has(ops, id, "auditor")
	if p, err := g.readProvider(g.ctx, g.p.ID); err != nil || p.GroupsError == "" || len(p.Groups) != 3 {
		t.Fatalf("%+v %v", p, err)
	}

	// The owner and whoever was added by hand stay as they are.
	if _, err := g.Store.Pool().Exec(g.ctx, `UPDATE paperboat.users SET email_verified=true WHERE id=$1`, g.owner); err != nil {
		t.Fatal(err)
	}
	var owner string
	if err := g.Store.Pool().QueryRow(g.ctx, `SELECT primary_email FROM paperboat.users WHERE id=$1`, g.owner).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	g.in(owner, []string{"Engineering"})
	g.in(owner, nil)
	g.has(eng, g.owner, "admin")
	bobMail := address("bob")
	bob := g.in(bobMail, []string{"Admins"})
	if _, err := g.Store.Pool().Exec(g.ctx, `UPDATE paperboat.team_members SET directory_user_id=NULL WHERE account_id=$1 AND team_id=$2`, bob, eng); err != nil {
		t.Fatal(err)
	}
	g.in(bobMail, []string{"Engineering"})
	g.has(eng, bob, "admin")
	g.has(ops, bob, "")
}

func TestAGroupMappingChanges(t *testing.T) {
	g := newGroups(t, true)
	eng, ops := g.team("eng"), g.team("ops")
	g.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.JoinTeamID = signinrules.RegistrationsEveryone, ops
	})
	g.maps(GroupRole{"Engineering", eng, "member"})
	ada := address("ada")
	id := g.in(ada, []string{"Engineering", "Later"})
	g.has(eng, id, "member")
	g.has(ops, id, "member") // the team for new people, as for everybody who may register
	g.maps(GroupRole{"Engineering", eng, "admin"}, GroupRole{"Later", ops, "admin"})
	g.has(eng, id, "admin")
	g.has(ops, id, "member") // not put there by a group
	g.maps()
	g.has(eng, id, "")
	g.maps(GroupRole{"Engineering", eng, "member"})
	g.has(eng, id, "") // joins at the next sign-in
	g.in(ada, []string{"Engineering"})
	g.has(eng, id, "member")

	for what, bad := range map[string]GroupRole{"a role nobody gives": {"A", eng, "owner"}, "billing, which is not here": {"A", eng, "billing"}, "no group": {"", eng, "member"}} {
		if _, err := g.SaveGroups(g.ctx, "operator_test", g.p.ID, []GroupRole{bad}); err != ErrInvalid {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if _, err := g.SaveGroups(g.ctx, "operator_test", g.p.ID, []GroupRole{{"A", "no-such-team", "member"}}); err != ErrTeamNotFound {
		t.Fatalf("no such team: %v", err)
	}

	// A person who disconnects the provider leaves what its groups gave.
	if _, err := g.Store.Pool().Exec(g.ctx, `UPDATE paperboat.user_credentials SET password_hash='x' WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := g.Disconnect(g.ctx, id, g.p.ID); err != nil {
		t.Fatal(err)
	}
	g.has(eng, id, "")
	state, browser := g.trip(t, g.ctx, g.issuer, g.p.ID, PurposeConnect, id)
	if _, err := g.FinishProvider(g.ctx, g.p.ID, "code", state, browser, id); err != nil {
		t.Fatal(err)
	}
	g.has(eng, id, "member")
	// Nobody loses a team because an admin removes the provider.
	if err := g.RemoveProvider(g.ctx, "operator_test", g.p.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.SyncGroups(g.ctx); err != nil {
		t.Fatal(err)
	}
	g.has(eng, id, "member")
}

func TestATestShowsTheGroupsAndSignsNobodyIn(t *testing.T) {
	g := newGroups(t, false)
	if _, err := g.UpdateProvider(g.ctx, "operator_test", g.p.ID, ProviderInput{Name: "Company", Issuer: g.issuer.URL, ClientID: "client"}); err != nil {
		t.Fatal(err) // off
	}
	if _, _, err := g.StartProvider(g.ctx, g.p.ID, purposeTest, ""); err != ErrInvalid {
		t.Fatalf("only an admin starts a test: %v", err)
	}
	email := address("nobody")
	for _, in := range []struct {
		groups any
		sent   bool
		names  []string
	}{{nil, false, nil}, {[]string{"b", "a"}, true, []string{"a", "b"}}} {
		g.issuer.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
		if in.groups != nil {
			g.issuer.Claims["groups"] = in.groups
		}
		state, browser := g.trip(t, g.ctx, g.issuer, g.p.ID, purposeTest, "")
		out, err := g.FinishProvider(g.ctx, g.p.ID, "code", state, browser, "")
		if err != nil || out.State != StateTested || out.Session != nil || out.Operator != nil || out.Groups.Sent != in.sent || !slices.Equal(out.Groups.Names, in.names) {
			t.Fatalf("%v: %+v %v", in.groups, out, err)
		}
		if p, err := g.readProvider(g.ctx, g.p.ID); err != nil || p.Tested == nil || p.Tested.Sent != in.sent || !slices.Equal(p.Tested.Names, in.names) {
			t.Fatalf("shown later: %+v %v", p.Tested, err)
		}
	}
	if n := g.count(t, `SELECT count(*) FROM paperboat.users WHERE primary_email=$1`, email); n != 0 {
		t.Fatal("a test made an account")
	}
}
