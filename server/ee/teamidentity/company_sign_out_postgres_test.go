package teamidentity

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func TestPostgresTheCompanyEndsASignIn(t *testing.T) {
	c := newCompany(t).live()
	lisa := c.account("company_lisa_"+c.x, "lisa@"+c.domain, true)
	mate := c.account("company_mate_"+c.x, "mate@"+c.domain, true)
	c.member(c.team, lisa, "member")
	c.member(c.team, mate, "member")
	for subject, account := range map[string]string{"lisa": lisa, "mate": mate} {
		c.person(subject, subject+"@"+c.domain)
		if out, err := c.signIn(account); err != nil || out.State != StateSignedIn {
			t.Fatalf("%s: %+v %v", subject, out, err)
		}
	}
	other := "company-other-" + c.x
	c.newTeam(other, mate)
	c.member(other, lisa, "member")
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1`, other)
	c.exec(`INSERT INTO paperboat.team_company_identities(team_id,issuer,subject,account_id,email,work) VALUES($1,$2,'lisa',$3,'lisa@'||$4,false)`, other, c.issuer.URL, lisa, c.domain)
	c.exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$1,$1,'c',now()+interval '1 day')`, lisa)
	company := func(team string) (id string) { // a browser that the company signed in
		t.Helper()
		if err := c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error {
			session, err := c.company.Auth.CreateCompanySessionTx(ctx, tx, lisa, team)
			id = session.ID
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const open = `SELECT revoked_at IS NULL FROM paperboat.sessions WHERE id=$1`
	mine, theirs := company(c.team), company(other)
	c.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=86400 WHERE team_id=ANY(ARRAY[$1,$2])`, c.team, other)

	st, err := c.Status(c.ctx, c.owner, c.team)
	if err != nil || st.SSO.SignOutURL != "https://api.example.test/v1/auth/teams/"+c.team+"/sign-out" {
		t.Fatalf("sign-out address %q %v", st.SSO.SignOutURL, err)
	}
	for what, token := range c.issuer.BadLogoutTokens(t, map[string]any{"sub": "lisa"}) {
		if err := c.CompanySignOut(c.ctx, c.team, token); !errors.Is(err, oidclogin.ErrLogoutToken) {
			t.Errorf("%s: %v", what, err)
		}
	}
	right := c.issuer.LogoutToken(map[string]any{"sub": "lisa", "sid": "s"})
	c.refused("a team without a provider", oidclogin.ErrLogoutToken, c.CompanySignOut(c.ctx, other, right))
	if err = c.CompanySignOut(c.ctx, c.team, c.issuer.LogoutToken(map[string]any{"sub": "nobody"})); err != nil {
		t.Fatalf("somebody unknown: %v", err)
	}
	if err = c.guard(lisa); err != nil {
		t.Fatalf("signed in: %v", err)
	}
	for range 2 { // the second one ends nothing more
		if err = c.CompanySignOut(c.ctx, c.team, right); err != nil {
			t.Fatal(err)
		}
	}
	c.refused("Lisa in the team", teams.ErrSSORequired, c.guard(lisa))
	if err = c.guard(mate); err != nil {
		t.Fatalf("somebody else in the team: %v", err)
	}
	c.is(true, "Lisa in another team", `SELECT paperboat.team_member_sso_ok($1,$2)`, other, lisa)
	c.is(false, "the session the company opened", open, mine)
	c.is(true, "the session another company opened", open, theirs)
	c.is(true, "Lisa's own session", open, lisa)
	c.is(true, "one audit line", `SELECT count(*)=1 FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='sso.signed_out'`, c.team)
	c.person("lisa", "lisa@"+c.domain)
	if out, err := c.signIn(lisa); err != nil || out.State != StateSignedIn || c.guard(lisa) != nil {
		t.Fatalf("signed in again: %+v %v", out, err)
	}

	// Without Require SSO, and when the team's sign-in time ran out already, what the company opened still ends.
	c.exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, c.team)
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=NULL WHERE team_id=$1`, c.team)
	mine = company(c.team)
	if err = c.CompanySignOut(c.ctx, c.team, right); err != nil {
		t.Fatal(err)
	}
	c.is(false, "the session the company opened, without Require SSO", open, mine)
	c.is(true, "its audit line", `SELECT count(*)=2 FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='sso.signed_out'`, c.team)
}
