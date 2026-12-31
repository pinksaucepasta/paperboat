package teamidentity

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A join that waits for its seat counts from the sign-in, not from the day the card works again.
func TestPostgresAWaitingJoinKeepsTheTimeOfItsSignIn(t *testing.T) {
	c := newCompany(t).live()
	seats := c.seats.(*fakeSeats)
	seats.declined = c.team
	c.exec(`UPDATE paperboat.teams SET sso_jit=true,sso_session_seconds=86400 WHERE team_id=$1`, c.team)
	waits := func(name string) string {
		t.Helper()
		account := c.account("company_"+name+"_"+c.x, name+"@"+c.domain, true)
		c.person(name, name+"@"+c.domain)
		if out, err := c.signIn(account); err != nil || out.State != StateJoining {
			t.Fatalf("%s with a declined card: %+v %v", name, out, err)
		}
		return account
	}
	signedIn := func(account, ago string) {
		t.Helper()
		c.exec(`UPDATE paperboat.team_jit_requests SET signed_in_at=now()-$3::interval,retry_after=NULL WHERE team_id=$1 AND account_id=$2`, c.team, account, ago)
	}
	requested := func(account string) string {
		return `SELECT EXISTS(SELECT 1 FROM paperboat.team_jit_requests WHERE team_id='` + c.team + `' AND account_id='` + account + `')`
	}
	fresh, old, again := waits("fresh"), waits("old"), waits("again")
	signedIn(fresh, "20 hours")
	signedIn(old, "25 hours")
	signedIn(again, "25 hours")
	c.person("again", "again@"+c.domain)
	if out, err := c.signIn(again); err != nil || out.State != StateJoining {
		t.Fatalf("a second sign-in: %+v %v", out, err)
	}

	seats.declined, seats.calls = "", nil
	if err := c.join(c.ctx, joinRequest{team: c.team, account: old, owner: c.owner}); !errors.Is(err, ErrNoAccess) || len(seats.calls) != 0 {
		t.Fatalf("a sign-in that has run out: %v, seats %v", err, seats.calls)
	}
	c.is(false, "it still waits", requested(old))
	c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id,signed_in_at) VALUES($1,$2,now()-interval '25 hours')`, c.team, old)
	if err := c.processJIT(c.ctx); err != nil {
		t.Fatal(err)
	}
	c.is(false, "it still waits for the worker", requested(old))
	c.is(false, "somebody joined with a sign-in that has run out", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2)`, c.team, old)
	c.is(true, "the sign-in is 20 hours old", `SELECT active AND sso_verified_at BETWEEN now()-interval '21 hours' AND now()-interval '19 hours' FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, c.team, fresh)
	c.is(true, "the second sign-in counts", `SELECT active AND sso_verified_at>now()-interval '10 minutes' FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, c.team, again)
}

// Without the company sign-in nobody is let in by it later either.
func TestPostgresWaitingJoinsEndWithTheCompanySignIn(t *testing.T) {
	c := newCompany(t).live()
	request := func() {
		c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id) VALUES($1,'company_waits') ON CONFLICT DO NOTHING`, c.team)
	}
	const waits = `SELECT EXISTS(SELECT 1 FROM paperboat.team_jit_requests WHERE team_id=$1)`
	write := func(connections ...Connection) {
		t.Helper()
		if err := c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error {
			return writeState(ctx, tx, c.team, OrganizationState{Connections: connections})
		}); err != nil {
			t.Fatal(err)
		}
	}
	request()
	write()
	c.is(true, "the team's own provider is still there", waits, c.team)
	in := c.settings()
	in.ClientID = "second-app"
	if _, err := c.SaveOIDC(c.ctx, c.owner, c.team, in); err != nil {
		t.Fatal(err)
	}
	c.person("owner", "owner@"+c.domain)
	c.issuer.Claims["aud"] = in.ClientID
	if _, err := c.test(); err != nil {
		t.Fatal(err)
	}
	c.is(false, "a join by the provider before waits", waits, c.team)
	request()
	if _, err := c.RemoveOIDC(c.ctx, c.owner, c.team); err != nil {
		t.Fatal(err)
	}
	c.is(false, "a join waits without a provider", waits, c.team)

	request()
	write(Connection{ID: "conn_1", State: "active"})
	c.is(true, "SAML is there", waits, c.team)
	write(Connection{ID: "conn_1", State: "active"})
	c.is(true, "the same SAML connection is read again", waits, c.team)
	write(Connection{ID: "conn_2", State: "active"})
	c.is(false, "a join by the SAML connection before waits", waits, c.team)
	request()
	write(Connection{ID: "conn_2", State: "active"})
	write(Connection{ID: "conn_2", State: "inactive"})
	c.is(false, "a join waits without SAML", waits, c.team)
}

// Who was removed and comes back is an ordinary member: neither their exemption nor their last sign-in is waiting for them.
func TestPostgresAnExemptionEndsWithTheMembership(t *testing.T) {
	c := newCompany(t).live()
	email := "back@" + c.domain
	account := c.account("company_back_"+c.x, email, true)
	c.member(c.team, account, "member")
	if _, err := c.SetExempt(c.ctx, c.owner, c.team, account, true); err != nil {
		t.Fatal(err)
	}
	c.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=86400 WHERE team_id=$1`, c.team)
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, c.team, account)
	if err := teams.MembershipTx(c.ctx, c.db, func(ctx context.Context, tx *db.Tx) error {
		return teams.RemoveMemberTx(ctx, tx, c.team, account)
	}); err != nil {
		t.Fatal(err)
	}
	id := c.invite(email)
	if _, err := teams.NewService(c.db).Accept(c.ctx, account, id, teams.AcceptRequest{OperationID: "accept-" + c.x}); err != nil {
		t.Fatal(err)
	}
	c.is(true, "invited again: exempt or signed in", `SELECT active AND NOT sso_exempt AND sso_verified_at IS NULL FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, c.team, account)
	if err := c.guard(account); !errors.Is(err, teams.ErrSSORequired) {
		t.Fatalf("invited again: %v, want the company sign-in", err)
	}
}
