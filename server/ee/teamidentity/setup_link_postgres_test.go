package teamidentity

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// setupLink makes a link as account and returns its token. The minute between two links is over.
func (c *company) setupLink(account, address string) string {
	c.t.Helper()
	c.exec(`UPDATE paperboat.team_setup_links SET created_at=created_at-interval '2 minutes' WHERE team_id=$1`, c.team)
	made, err := c.CreateSetupLink(c.ctx, account, c.team, address)
	if err != nil || made.Status.SetupLink == nil || made.Status.SetupLink.OpenedAt != nil {
		c.t.Fatalf("make a setup link: %+v %v", made.Status.SetupLink, err)
	}
	token, ok := strings.CutPrefix(made.URL, "https://console.example.test/setup#token=")
	if !ok || len(token) < 40 {
		c.t.Fatal("the link does not carry its token behind #")
	}
	c.is(false, "the token is stored", `SELECT EXISTS(SELECT 1 FROM paperboat.team_setup_links l WHERE l.team_id=$1 AND l::text LIKE '%'||$2||'%') OR EXISTS(SELECT 1 FROM paperboat.audit_events WHERE resource_id=$1 AND metadata::text LIKE '%'||$2||'%')`, c.team, token)
	return token
}

// opened is a browser the link was opened in, as the routes see it.
func (c *company) opened(token string) context.Context {
	c.t.Helper()
	session, visit, err := c.OpenSetupLink(c.ctx, token)
	if err != nil || visit.Team != "Acme" || visit.TeamID != c.team {
		c.t.Fatalf("open the link: %+v %v", visit, err)
	}
	setup, err := c.SetupOf(c.ctx, session)
	if err != nil || setup.Team != c.team {
		c.t.Fatalf("the browser of the link: %+v %v", setup, err)
	}
	return setup.Context(c.ctx)
}

// setupTest goes to the provider and back in the link's browser. user is who is signed in to Paperboat there, or empty.
func (c *company) setupTest(ctx context.Context, maker, user string) (SignedIn, error) {
	c.t.Helper()
	address, browser, err := c.StartTest(ctx, maker, c.team)
	if err = c.travel(address, browser, err); err != nil {
		return SignedIn{}, err
	}
	return c.FinishCompanySignIn(ctx, c.team, "code", c.state, c.browser, user)
}

// Somebody without an account sets the whole company up with the link of an admin.
func TestPostgresSetupLink(t *testing.T) {
	c := newCompany(t)
	t.Cleanup(mailtest.On(t, c.db))
	admin := c.account("company_admin_"+c.x, "admin@"+c.domain, true)
	c.member(c.team, admin, "admin")
	member := c.account("company_member_"+c.x, "member@"+c.domain, true)
	c.member(c.team, member, "member")
	_, err := c.CreateSetupLink(c.ctx, member, c.team, "")
	c.refused("a member makes a link", ErrForbidden, err)
	_, err = c.CreateSetupLink(c.ctx, admin, c.team, "Somebody <it@else.test>")
	c.refused("a made-up address", ErrInvalid, err)
	c.exec(`UPDATE paperboat.team_members SET sso_exempt=true WHERE team_id=$1 AND account_id=$2`, c.team, member)

	it := "it" + c.x + "@else.test"
	token := c.setupLink(admin, it)
	c.is(true, "the IT person got the link", `SELECT count(*)=1 FROM paperboat.transactional_mail_outbox WHERE payload->'to'->>0=$1 AND payload->>'text' LIKE '%/setup#token='||$2||'%'`, it, token)
	_, err = c.CreateSetupLink(c.ctx, admin, c.team, it)
	c.refused("another link in the same minute", ErrSetupLinkSoon, err)
	ctx := c.opened(token)
	other := c.opened(token)
	c.is(true, "each admin hears once that it was opened", `SELECT count(*)=2 AND count(DISTINCT payload->'to'->>0)=2 FROM paperboat.transactional_mail_outbox WHERE payload->>'subject'='Paperboat: The setup link of Acme was opened' AND payload->>'text' LIKE '%admin@'||$1||'%'`, c.domain)

	st, err := c.Status(ctx, admin, c.team)
	if err != nil || len(st.SSO.Exempt) != 0 || len(st.Directory.OthersMade) != 0 || len(st.Directory.Groups) != 0 || st.CanMapAdmins || st.SetupLink != nil {
		t.Fatalf("the link shows people: %+v %v", st, err)
	}
	c.refused("finish with nothing set up", ErrSetupNotDone, c.FinishSetup(ctx))

	if st, err = c.AddDomain(ctx, admin, c.team, c.domain); err != nil {
		t.Fatal(err)
	}
	record := st.SSO.Domains[len(st.SSO.Domains)-1]
	c.dns[record.RecordName] = []string{record.RecordValue}
	if _, err = c.VerifyDomain(other, admin, c.team, c.domain); err != nil {
		t.Fatal(err)
	}
	if st, err = c.SaveOIDC(ctx, admin, c.team, c.settings()); err != nil || st.SSO.OIDC != nil {
		t.Fatalf("settings before their test: %+v %v", st.SSO, err)
	}
	// Their provider names the admin who made the link: the test turns the sign-in on and is nobody's sign-in.
	c.person("it", "admin@"+c.domain)
	if out, err := c.setupTest(ctx, admin, ""); err != nil || out.State != StateTested || out.Session != nil {
		t.Fatalf("the test: %+v %v", out, err)
	}
	c.is(true, "the provider is in use", `SELECT live FROM paperboat.team_oidc_providers WHERE team_id=$1`, c.team)
	c.is(false, "the test connected the admin or counted for them", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE team_id=$1) OR EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND sso_verified_at IS NOT NULL)`, c.team)
	if made, err := c.CreateSCIMToken(ctx, admin, c.team); err != nil || made.Token == "" {
		t.Fatalf("a SCIM token: %v", err)
	}
	c.is(true, "the log names the link", `SELECT bool_and(actor_user_id=$2 AND actor_token_id LIKE 'setup\_%') FROM paperboat.audit_events WHERE resource_id=$1 AND event_type IN ('sso.domain_verified','sso.provider_live','directory.token_created','sso.setup_link_opened')`, c.team, admin)
	c.is(true, "the mails name the link", `SELECT count(*)=2 FROM paperboat.transactional_mail_outbox WHERE payload->>'subject'='Paperboat: The company sign-in of Acme was set up' AND payload->>'text' LIKE '%With the setup link made by admin@'||$1||'.%'`, c.domain)

	if err = c.FinishSetup(ctx); err != nil {
		t.Fatal(err)
	}
	c.is(true, "each admin hears that it is finished", `SELECT count(*)=2 FROM paperboat.transactional_mail_outbox WHERE payload->>'subject'='Paperboat: The setup of Acme is finished' AND payload->>'text' LIKE '%admin@'||$1||'%'`, c.domain)
	_, err = c.Status(other, admin, c.team)
	c.refused("the other browser after the end", ErrSetupLinkEnded, err)
	_, _, err = c.OpenSetupLink(c.ctx, token)
	c.refused("the link after the end", ErrSetupLinkEnded, err)
}

// Everything that ends the link, and what it never does.
func TestPostgresSetupLinkEnds(t *testing.T) {
	c := newCompany(t).live()
	admin := c.account("company_admin_"+c.x, "admin"+c.x+"@else.test", true)
	c.member(c.team, admin, "admin")
	ends := func(what string, want error, end func(), back string) {
		t.Helper()
		token := c.setupLink(admin, "")
		ctx := c.opened(token)
		if _, err := c.Status(ctx, admin, c.team); err != nil {
			t.Fatalf("%s: before: %v", what, err)
		}
		end()
		_, err := c.Status(ctx, admin, c.team)
		c.refused(what+": read", want, err)
		_, err = c.SaveOIDC(ctx, admin, c.team, c.settings())
		c.refused(what+": change", want, err)
		_, _, err = c.OpenSetupLink(c.ctx, token)
		c.refused(what+": open", want, err)
		if back != "" {
			c.exec(back, c.team, admin)
		}
	}
	ends("cancelled", ErrSetupLinkEnded, func() {
		if st, err := c.CancelSetupLink(c.ctx, c.owner, c.team); err != nil || st.SetupLink != nil {
			t.Fatalf("cancel: %+v %v", st.SetupLink, err)
		}
	}, "")
	ends("replaced", ErrSetupLinkEnded, func() { c.setupLink(c.owner, "") }, "")
	ends("expired", ErrSetupLinkEnded, func() {
		c.exec(`UPDATE paperboat.team_setup_links SET expires_at=now()-interval '1 second' WHERE team_id=$1`, c.team)
	}, "")
	ends("its maker is no admin any more", ErrSetupLinkEnded, func() {
		c.exec(`UPDATE paperboat.team_members SET role='member' WHERE team_id=$1 AND account_id=$2`, c.team, admin)
	}, `UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`)
	ends("its maker left", ErrSetupLinkEnded, func() {
		c.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, c.team, admin)
	}, `UPDATE paperboat.team_members SET active=true WHERE team_id=$1 AND account_id=$2`)
	ends("the plan ended", ErrNeedsPlan, func() {
		c.exec(`UPDATE paperboat.billing_workspaces SET state='canceled',period_end=now()-interval '1 day' WHERE team_id=$1`, c.team)
	}, `UPDATE paperboat.billing_workspaces SET state='active',period_end=now()+interval '30 days' WHERE team_id=$1 AND $2<>''`)

	// The company sign-in of whoever made the link runs out: the link goes on, their own access does not.
	token := c.setupLink(admin, "")
	ctx := c.opened(token)
	c.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=60 WHERE team_id=$1`, c.team)
	if _, err := c.Status(c.ctx, admin, c.team); err == nil {
		t.Fatal("the admin reads the settings without a company sign-in")
	}
	if _, err := c.Status(ctx, admin, c.team); err != nil {
		t.Fatalf("the link: %v", err)
	}

	// A test that the link began ends in a browser of that link only, and an admin's own test never as the link.
	c.person("it", "somebody@"+c.domain)
	address, browser, err := c.StartTest(ctx, admin, c.team)
	if err = c.travel(address, browser, err); err != nil {
		t.Fatal(err)
	}
	if _, err = c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, ""); err == nil {
		t.Fatal("a browser without the link finished its test")
	}
	if out, err := c.setupTest(ctx, admin, ""); err != nil || out.State != StateTested {
		t.Fatalf("the link's own test: %+v %v", out, err)
	}

	// SAML that works is not changed through the link: WorkOS's page could remove it.
	c.exec(`DELETE FROM paperboat.team_oidc_providers WHERE team_id=$1`, c.team)
	c.exec(`INSERT INTO paperboat.team_identity_state(team_id,connections) VALUES($1,'[{"id":"conn_1","state":"active"}]') ON CONFLICT (team_id) DO UPDATE SET connections=EXCLUDED.connections`, c.team)
	if _, err = c.PortalLink(ctx, admin, c.team, "sso"); !errors.Is(err, ErrSetupOwnerOnly) && !errors.Is(err, ErrNeedsSAMLAddon) {
		t.Fatalf("the portal of a working connection: %v", err)
	}

	// At most ten browsers at once; the first gives way.
	sessions := []string{}
	for range setupSessionsMax + 1 {
		session, _, err := c.OpenSetupLink(c.ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, session)
	}
	open := slices.DeleteFunc(slices.Clone(sessions), func(session string) bool { _, err := c.SetupOf(c.ctx, session); return err != nil })
	if len(open) != setupSessionsMax || slices.Contains(open, sessions[0]) {
		t.Fatalf("%d browsers of one link, want %d without the first", len(open), setupSessionsMax)
	}
}
