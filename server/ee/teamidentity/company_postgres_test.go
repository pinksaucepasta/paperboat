package teamidentity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

const companyKey = "company-sign-in-test-encryption-key"

// company is a team whose admin sets up a sign-in at a provider that says what a test wants.
type company struct {
	*Service
	t                      *testing.T
	ctx                    context.Context
	x, team, owner, domain string
	issuer                 *oidclogintest.Issuer
	dns                    map[string][]string
	dnsErr                 error
	state, browser         string
}

func newCompany(t *testing.T) *company {
	store := testStore(t)
	x := fmt.Sprint(time.Now().UnixNano())
	c := &company{t: t, ctx: context.Background(), x: x, team: "company-" + x, owner: "company_owner_" + x, domain: "acme" + x + ".test", issuer: oidclogintest.New(t), dns: map[string][]string{}}
	c.Service = New(store, &fakeWorkOS{org: "org_company_" + x}, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", &fakeSeats{db: store})
	c.ConfigureCompany(Company{
		OIDC: &oidclogin.Client{HTTP: c.issuer.Client(), Key: companyKey}, EncryptionKey: companyKey, ConsoleOrigin: "https://console.example.test", PublicBaseURL: "https://api.example.test", AgentLifetime: 30 * 24 * time.Hour,
		Google: "https://google.example.test", Microsoft: "https://microsoft.example.test",
		TXT: func(_ context.Context, name string) ([]string, error) { return c.dns[name], c.dnsErr },
	})
	a := auth.NewService(store, nil, nil, []string{"company-session-key"}, true)
	a.RequireProviderSessions(companyKey) // as on our cloud
	c.ConfigureAuth(a)
	c.account(c.owner, "owner@"+c.domain, true)
	c.newTeam(c.team, c.owner)
	return c
}

func (c *company) exec(q string, args ...any) {
	c.t.Helper()
	if _, err := c.db.SQL().ExecContext(c.ctx, q, args...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *company) is(want bool, what, q string, args ...any) {
	c.t.Helper()
	var got bool
	if err := c.db.SQL().QueryRowContext(c.ctx, q, args...).Scan(&got); err != nil || got != want {
		c.t.Fatalf("%s: %v (%v), want %v", what, got, err, want)
	}
}

func (c *company) account(id, email string, confirmed bool) string {
	c.t.Helper()
	c.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,'workos_'||$1,$2,'active',$3)`, id, email, confirmed)
	return id
}

func (c *company) newTeam(team, owner string) {
	c.t.Helper()
	c.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Acme')`, team, owner)
	c.member(team, owner, "admin")
	c.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active',50,now()-interval '1 day',now()+interval '30 days')`, team)
}

func (c *company) member(team, account, role string) {
	c.t.Helper()
	c.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,$3,true)`, team, account, role)
}

func (c *company) invite(email string) string {
	c.t.Helper()
	id := "invitation_" + strings.NewReplacer("@", "_", ".", "_").Replace(email)
	c.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) VALUES($1,$2,$3,$4,now()+interval '1 day','member')`, id, c.team, email, c.owner)
	return id
}

// record puts the TXT record of the team's domain into DNS.
func (c *company) record(owner, team string) {
	c.t.Helper()
	st, err := c.AddDomain(c.ctx, owner, team, c.domain)
	if err != nil {
		c.t.Fatal(err)
	}
	d := st.SSO.Domains[len(st.SSO.Domains)-1]
	if d.State != "pending" || d.RecordName != "_paperboat-company."+c.domain {
		c.t.Fatalf("domain = %+v", d)
	}
	c.dns[d.RecordName] = append(c.dns[d.RecordName], d.RecordValue)
}

func (c *company) settings() OIDCSettings {
	return OIDCSettings{Kind: KindOther, Address: c.issuer.URL, ClientID: "client", ClientSecret: "client secret"}
}

// live sets the whole company sign-in up: domain, provider, test.
func (c *company) live() *company {
	c.t.Helper()
	c.record(c.owner, c.team)
	if _, err := c.VerifyDomain(c.ctx, c.owner, c.team, c.domain); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.SaveOIDC(c.ctx, c.owner, c.team, c.settings()); err != nil {
		c.t.Fatal(err)
	}
	c.person("owner", "owner@"+c.domain)
	if out, err := c.test(); err != nil || out.State != StateTested {
		c.t.Fatalf("test sign-in: %+v %v", out, err)
	}
	return c
}

func (c *company) person(subject, email string) {
	c.issuer.Claims = map[string]any{"sub": subject, "email": email, "email_verified": true, "name": "Lisa"}
}

func (c *company) travel(address, browser string, err error) error {
	c.t.Helper()
	if err != nil {
		return err
	}
	u, _ := url.Parse(address)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != "https://console.example.test/login/team/"+c.team+"/callback" {
		c.t.Fatalf("address %q", address)
	}
	c.issuer.Challenge, c.issuer.Nonce = q.Get("code_challenge"), q.Get("nonce")
	c.state, c.browser = q.Get("state"), browser
	return nil
}

func (c *company) test() (SignedIn, error) {
	c.t.Helper()
	address, browser, err := c.StartTest(c.ctx, c.owner, c.team)
	if err = c.travel(address, browser, err); err != nil {
		return SignedIn{}, err
	}
	return c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, c.owner)
}

// signIn goes to the company and back: with the account user, or as whoever the company says.
func (c *company) signIn(user string) (SignedIn, error) {
	c.t.Helper()
	account := AccountWork
	if user != "" {
		account = AccountThis
	}
	address, browser, err := c.StartCompanySignIn(c.ctx, c.team, account, user, "")
	if err = c.travel(address, browser, err); err != nil {
		return SignedIn{}, err
	}
	return c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, user)
}

func (c *company) refused(what string, want error, err error) {
	c.t.Helper()
	if !errors.Is(err, want) {
		c.t.Fatalf("%s: %v, want %v", what, err, want)
	}
}

func (c *company) guard(account string) error {
	return c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error { return teams.SSOGuardTx(ctx, tx, c.team, account) })
}

// Two teams cannot have one domain, and a team only gets one whose DNS it controls.
func TestPostgresCompanyDomainBelongsToWhoControlsItsDNS(t *testing.T) {
	c := newCompany(t)
	for _, no := range []string{"com", "co.uk", "*.acme.test", "10.0.0.1", "localhost", "a b.test", ""} {
		_, err := c.AddDomain(c.ctx, c.owner, c.team, no)
		c.refused(no, ErrDomain, err)
	}
	outsider := c.account("company_outsider_"+c.x, "outsider@else.test", true)
	_, err := c.AddDomain(c.ctx, outsider, c.team, c.domain)
	c.refused("a stranger", ErrNotFound, err)
	if _, err = c.AddDomain(c.ctx, c.owner, c.team, c.domain); err != nil {
		t.Fatal(err)
	}
	_, err = c.VerifyDomain(c.ctx, c.owner, c.team, c.domain)
	c.refused("no record", ErrDomainRecord, err)
	c.dnsErr = errors.New("no answer")
	_, err = c.VerifyDomain(c.ctx, c.owner, c.team, c.domain)
	c.refused("no answer", ErrDomainLookup, err)
	c.dnsErr = nil

	// Another team's record does not prove it for this one.
	other := "company-other-" + c.x
	c.newTeam(other, outsider)
	c.record(outsider, other)
	_, err = c.VerifyDomain(c.ctx, c.owner, c.team, c.domain)
	c.refused("another team's record", ErrDomainRecord, err)
	c.record(c.owner, c.team)
	if st, err := c.VerifyDomain(c.ctx, c.owner, c.team, c.domain); err != nil || st.SSO.Domains[0].State != "verified" {
		t.Fatalf("verified: %+v %v", st.SSO.Domains, err)
	}
	_, err = c.VerifyDomain(c.ctx, outsider, other, c.domain)
	c.refused("one domain, two teams", ErrDomainTaken, err)
	// Whoever takes the DNS over later proves it anew, once the old record is gone.
	name := recordLabel + c.domain
	c.dns[name] = c.dns[name][:1]
	if _, err = c.VerifyDomain(c.ctx, outsider, other, c.domain); err != nil {
		t.Fatal(err)
	}
	c.is(false, "the first team keeps the domain", `SELECT EXISTS(SELECT 1 FROM paperboat.team_sso_domains WHERE team_id=$1)`, c.team)
}

// The settings count only after a test sign-in; until then members keep the ones before.
func TestPostgresCompanyProviderNeedsATest(t *testing.T) {
	c := newCompany(t)
	yes := true
	_, err := c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{Required: &yes})
	c.refused("require without a provider", ErrNotReady, err)
	if _, err = c.SaveOIDC(c.ctx, c.owner, c.team, c.settings()); err != nil {
		t.Fatal(err)
	}
	c.person("owner", "owner@"+c.domain)
	_, err = c.test()
	c.refused("test without a domain", ErrDomainMissing, err)
	c.record(c.owner, c.team)
	if _, err = c.VerifyDomain(c.ctx, c.owner, c.team, c.domain); err != nil {
		t.Fatal(err)
	}
	_, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{Required: &yes})
	c.refused("require without a test", ErrNotReady, err)
	_, err = c.signIn("")
	c.refused("a member before the test", ErrNoCompanyProvider, err)
	c.person("owner", "owner@else.test")
	_, err = c.test()
	c.refused("test with an address of another domain", ErrNotCompanyAddress, err)
	c.person("owner", "owner@"+c.domain)
	if _, err = c.test(); err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(c.ctx, c.owner, c.team)
	if err != nil || st.SSO.Kind != "oidc" || st.SSO.OIDC == nil || st.SSO.OIDCUntested != nil {
		t.Fatalf("after the test: %+v %v", st.SSO, err)
	}
	var sealed []byte
	if err = c.db.SQL().QueryRowContext(c.ctx, `SELECT client_secret_cipher FROM paperboat.team_oidc_providers WHERE team_id=$1`, c.team).Scan(&sealed); err != nil || strings.Contains(string(sealed), "client secret") {
		t.Fatalf("the secret is stored open: %v", err)
	}
	if open, err := secrets.Decrypt(companyKey, sealed); err != nil || open != "client secret" {
		t.Fatalf("the secret does not open: %v", err)
	}
	if _, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{Required: &yes}); err != nil {
		t.Fatal(err)
	}
	_, err = c.RemoveOIDC(c.ctx, c.owner, c.team)
	c.refused("remove while required", ErrStillRequired, err)
	_, err = c.RemoveDomain(c.ctx, c.owner, c.team, c.domain)
	c.refused("remove the last domain while required", ErrStillRequired, err)

	// New settings wait; the ones in use stay. The saved secret is not sent to another address.
	next := oidclogintest.New(t)
	in := c.settings()
	in.Address, in.ClientSecret = next.URL, ""
	c.company.OIDC = &oidclogin.Client{HTTP: next.Client(), Key: companyKey}
	_, err = c.SaveOIDC(c.ctx, c.owner, c.team, in)
	c.refused("the saved secret for another address", oidclogin.ErrInvalid, err)
	in.ClientSecret = "another secret"
	if st, err = c.SaveOIDC(c.ctx, c.owner, c.team, in); err != nil || st.SSO.OIDC.Issuer != c.issuer.URL || st.SSO.OIDCUntested.Issuer != next.URL {
		t.Fatalf("new settings: %+v %v", st.SSO, err)
	}
}

// Nobody makes our server ask addresses inside our network, and no address without HTTPS.
func TestPostgresCompanyProviderIsOnThePublicInternet(t *testing.T) {
	c := newCompany(t)
	inside := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the server asked a private address") }))
	defer inside.Close()
	c.company.OIDC = &oidclogin.Client{HTTP: oidclogin.HTTPClient(publicdial.Client(time.Second).Transport), Key: companyKey}
	in := c.settings()
	in.Address = inside.URL
	_, err := c.SaveOIDC(c.ctx, c.owner, c.team, in)
	c.refused("private address", oidclogin.ErrUnreachable, err)
	if !errors.Is(err, publicdial.ErrPrivateAddress) {
		t.Fatalf("refused for another reason: %v", err)
	}
	for _, address := range []string{"http://idp.example.test", "https://user@idp.example.test", "https://idp.example.test?x=1", "idp.example.test", ""} {
		in.Address = address
		_, err = c.SaveOIDC(c.ctx, c.owner, c.team, in)
		c.refused(address, oidclogin.ErrInvalid, err)
	}
	outsider := c.account("company_out_"+c.x, "out@else.test", true)
	_, err = c.SaveOIDC(c.ctx, outsider, c.team, in)
	if err == nil {
		t.Fatal("a stranger saved the team's provider")
	}
}

// Google's and Microsoft's own rules hold whatever the admin calls the provider.
func TestCompanyIssuers(t *testing.T) {
	c := Company{Google: "https://google.example.test", Microsoft: "https://microsoft.example.test"}
	const tenant = "11111111-2222-3333-4444-555555555555"
	for _, in := range []struct{ kind, address, wantKind, wantIssuer string }{
		{KindGoogle, "", KindGoogle, "https://google.example.test"},
		{KindOther, "https://google.example.test/", KindGoogle, "https://google.example.test"},
		{KindMicrosoft, tenant, KindMicrosoft, "https://microsoft.example.test/" + tenant + "/v2.0"},
		{KindOther, "https://microsoft.example.test/" + tenant + "/v2.0", KindMicrosoft, "https://microsoft.example.test/" + tenant + "/v2.0"},
		{KindOkta, "acme.okta.example.test", KindOkta, "https://acme.okta.example.test"},
		{KindOther, "https://idp.example.test/", KindOther, "https://idp.example.test/"},
	} {
		if kind, issuer, err := c.issuer(in.kind, in.address); err != nil || kind != in.wantKind || issuer != in.wantIssuer {
			t.Errorf("%s %q = %s %s %v", in.kind, in.address, kind, issuer, err)
		}
	}
	for _, in := range [][2]string{{KindMicrosoft, "common"}, {KindMicrosoft, "organizations"}, {KindMicrosoft, "consumers"}, {KindMicrosoft, microsoftPersonal}, {KindMicrosoft, ""},
		{KindOther, "https://microsoft.example.test/common/v2.0"}, {KindOther, "https://MICROSOFT.example.test/common/v2.0"}, {"saml", "x"}} {
		if _, issuer, err := c.issuer(in[0], in[1]); err == nil {
			t.Errorf("%v accepted as %s", in, issuer)
		}
	}
}

// Only somebody whose address the company vouches for, in a domain the team has proved, comes in.
func TestPostgresCompanySignInTrustsOnlyProvedAddresses(t *testing.T) {
	c := newCompany(t).live()
	jit := true
	if _, err := c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{JIT: &jit}); err != nil {
		t.Fatal(err)
	}
	victim := c.account("company_victim_"+c.x, "victim"+c.x+"@else.test", true)
	for _, in := range []struct {
		what   string
		claims map[string]any
		want   error
	}{
		{"an address of a domain the team does not own", map[string]any{"sub": "evil", "email": "victim" + c.x + "@else.test", "email_verified": true}, ErrNotCompanyAddress},
		{"a domain that only looks like it", map[string]any{"sub": "evil", "email": "a@evil" + c.domain, "email_verified": true}, ErrNotCompanyAddress},
		{"two addresses in one", map[string]any{"sub": "evil", "email": "a@" + c.domain + "@else.test", "email_verified": true}, ErrNotCompanyAddress},
		{"an address the provider does not confirm", map[string]any{"sub": "evil", "email": "a@" + c.domain, "email_verified": false}, ErrNoEmail},
		{"nothing said about the address", map[string]any{"sub": "evil", "email": "a@" + c.domain}, ErrNoEmail},
	} {
		c.issuer.Claims = in.claims
		_, err := c.signIn("")
		c.refused(in.what, in.want, err)
	}
	c.is(false, "the victim is connected", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE account_id=$1)`, victim)

	// A private Google account may have a work address: the company's Workspace has to stand behind it.
	c.exec(`UPDATE paperboat.team_oidc_providers SET kind='google' WHERE team_id=$1`, c.team)
	c.person("google", "g"+c.x+"@"+c.domain)
	_, err := c.signIn("")
	c.refused("a private Google account", ErrNotCompanyAddress, err)
	c.issuer.Claims["hd"] = "else.test"
	_, err = c.signIn("")
	c.refused("another Workspace", ErrNotCompanyAddress, err)
	c.issuer.Claims["hd"] = c.domain
	if _, err = c.signIn(""); err != nil {
		t.Fatal(err)
	}
	// Microsoft says nothing about addresses; the team's own tenant gave it. A "no" stays a no.
	c.exec(`UPDATE paperboat.team_oidc_providers SET kind='microsoft' WHERE team_id=$1`, c.team)
	c.issuer.Claims = map[string]any{"sub": "ms", "email": "ms" + c.x + "@" + c.domain}
	if _, err = c.signIn(""); err != nil {
		t.Fatal(err)
	}
	c.issuer.Claims = map[string]any{"sub": "ms2", "email": "ms2@" + c.domain, "email_verified": "false"}
	_, err = c.signIn("")
	c.refused("Microsoft says no", ErrNoEmail, err)
	c.exec(`UPDATE paperboat.team_oidc_providers SET kind='other' WHERE team_id=$1`, c.team)

	// The domain was sold and the record is gone: its new owner's addresses find nobody's account.
	c.account("company_old_"+c.x, "old@"+c.domain, true)
	c.dns = map[string][]string{}
	c.person("new owner", "old@"+c.domain)
	_, err = c.signIn("")
	c.refused("the record is gone", ErrDomainLapsed, err)
}

// The company's subject says who somebody is here; its address opens nothing. Existing accounts are connected from their own
// sign-in, and the company alone never opens them afterwards either.
func TestPostgresCompanySubjectIsThePerson(t *testing.T) {
	c := newCompany(t).live()
	anna, bob := c.account("company_anna_"+c.x, "anna@"+c.domain, true), c.account("company_bob_"+c.x, "bob@"+c.domain, true)
	c.member(c.team, anna, "member")
	c.member(c.team, bob, "member")
	c.person("subject-anna", "anna@"+c.domain)
	c.first("anna is not signed in", "anna@"+c.domain)
	out, err := c.signIn(anna)
	if err != nil || out.State != StateSignedIn || out.Session != nil {
		t.Fatalf("anna connects her own account: %+v %v", out, err)
	}
	c.first("anna is connected, and signed out", "anna@"+c.domain)
	// Anna's address at the company becomes bob's: she stays anna.
	c.person("subject-anna", "bob@"+c.domain)
	if out, err = c.signIn(anna); err != nil || out.Session != nil {
		t.Fatalf("the address moved the person: %+v %v", out, err)
	}
	c.first("the address of somebody else", "") // it does not say whose account this one is connected to
	// Somebody new at the company with anna's address does not become anna.
	c.person("subject-new", "anna@"+c.domain)
	c.first("the address of a connected account", "anna@"+c.domain)
	c.person("subject-bob", "bob@"+c.domain)
	if out, err = c.signIn(bob); err != nil || out.Session != nil {
		t.Fatalf("bob: %+v %v", out, err)
	}
	c.person("subject-new", "bob@"+c.domain)
	_, err = c.signIn(bob)
	c.refused("a second company account on bob's account", ErrOtherCompanyUser, err)
	// One company account, one account here.
	c.person("subject-anna", "anna@"+c.domain)
	_, err = c.signIn(bob)
	c.refused("anna's company account on bob's account", ErrConnectedElse, err)
	// An account whose address was never confirmed may be anybody's.
	c.account("company_squat_"+c.x, "ceo@"+c.domain, false)
	c.invite("ceo@" + c.domain)
	c.person("subject-ceo", "ceo@"+c.domain)
	c.first("an unconfirmed account", "ceo@"+c.domain)
}

// first expects the page "You already have a Paperboat account" with address for whoever the company names, and no session.
func (c *company) first(what, address string) {
	c.t.Helper()
	sessions := func() (n int) {
		if err := c.db.SQL().QueryRowContext(c.ctx, `SELECT count(*) FROM paperboat.sessions WHERE company_team_id LIKE '%'||$1`, c.x).Scan(&n); err != nil {
			c.t.Fatal(err)
		}
		return n
	}
	before := sessions()
	out, err := c.signIn("")
	var first *AccountFirstError
	if !errors.As(err, &first) || first.Email != address || out.Session != nil || sessions() != before {
		c.t.Fatalf("%s: %+v %v, want to sign in to %q first", what, out, err, address)
	}
}

// swap makes another provider the team's, set up and tested by one of its admins.
func (c *company) swap(admin string) {
	c.t.Helper()
	c.issuer = oidclogintest.New(c.t)
	c.company.OIDC.HTTP = c.issuer.Client()
	if _, err := c.SaveOIDC(c.ctx, admin, c.team, c.settings()); err != nil {
		c.t.Fatal(err)
	}
	c.person("admin-at-new-provider", "somebody@"+c.domain)
	address, browser, err := c.StartTest(c.ctx, admin, c.team)
	if err = c.travel(address, browser, err); err != nil {
		c.t.Fatal(err)
	}
	if out, err := c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, admin); err != nil || out.State != StateTested {
		c.t.Fatalf("the admin's own provider: %+v %v", out, err)
	}
}

// An admin of the team, not its owner, sets a provider of their own that says whatever they like: any address of the team's
// domain, any subject. It opens nobody's account, whoever that is and whatever the team's rules let in.
func TestPostgresAnAdminsOwnProviderOpensNoAccount(t *testing.T) {
	c := newCompany(t).live()
	admin := c.account("company_admin_"+c.x, "admin"+c.x+"@else.test", true)
	c.member(c.team, admin, "admin")
	member := c.account("company_member_"+c.x, "member@"+c.domain, true)
	c.member(c.team, member, "member")
	c.person("subject-member", "member@"+c.domain)
	if _, err := c.signIn(member); err != nil {
		t.Fatal(err)
	}
	c.person("subject-new", "made@"+c.domain)
	c.invite("made@" + c.domain)
	made, err := c.signIn("")
	if err != nil || made.Session == nil {
		t.Fatalf("a new person: %+v %v", made, err)
	}
	outside := c.account("company_outside_"+c.x, "outside@"+c.domain, true)
	elsewhere := c.account("company_elsewhere_"+c.x, "elsewhere@"+c.domain, true)
	c.newTeam("other-"+c.x, elsewhere)
	operator := c.account("company_operator_"+c.x, "operator@"+c.domain, true)
	c.exec(`UPDATE paperboat.users SET role='operations' WHERE id=$1`, operator)
	jit := true
	if _, err := c.UpdateSSO(c.ctx, admin, c.team, SSOSettings{JIT: &jit}); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(mailtest.On(t, c.db))
	c.swap(admin)
	for _, who := range []string{"owner", "member", "made", "outside", "elsewhere", "operator"} {
		for _, subject := range []string{"evil-" + who, "subject-member", "subject-new"} {
			c.person(subject, who+"@"+c.domain)
			c.first(who+" as "+subject, who+"@"+c.domain)
			// Nor does it put them into the admin's own account, or the admin into theirs.
			if out, err := c.signIn(admin); err == nil {
				t.Fatalf("%s on the admin's account: %+v", who, out)
			}
		}
	}
	c.is(false, "somebody is connected to the admin's provider", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE team_id=$1 AND issuer=$2)`, c.team, c.issuer.URL)
	c.is(false, "somebody outside joined", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=ANY($2))`, c.team, []string{outside, elsewhere, operator})
	// The owner and the admins hear of it, with who did it.
	c.mailed("changed", admin)

	// A real change of provider: everybody connects their own account once more.
	c.person("subject-at-the-new-one", "member@"+c.domain)
	if out, err := c.signIn(member); err != nil || out.State != StateSignedIn || out.Session != nil {
		t.Fatalf("the member connects again: %+v %v", out, err)
	}
	c.first("connected again, and signed out", "member@"+c.domain)
	if _, err := c.RemoveOIDC(c.ctx, admin, c.team); err != nil {
		t.Fatal(err)
	}
	c.mailed("removed", admin)
}

// mailed: the owner and the admin each got one notice of what actor did, a member none.
func (c *company) mailed(what, actor string) {
	c.t.Helper()
	var to []string
	if err := c.db.Pool().QueryRow(c.ctx, `SELECT coalesce(array_agg(payload->'to'->>0 ORDER BY payload->'to'->>0),'{}') FROM paperboat.transactional_mail_outbox m, paperboat.users u
 WHERE u.id=$1 AND payload->>'subject'='Paperboat: The company sign-in of Acme was '||$2 AND payload->>'text' LIKE '%By '||u.primary_email||'.%' AND payload->>'text' LIKE '%'||$3||'%'`, actor, what, c.team).Scan(&to); err != nil {
		c.t.Fatal(err)
	}
	if want := []string{"admin" + c.x + "@else.test", "owner@" + c.domain}; !slices.Equal(to, want) {
		c.t.Fatalf("mail that it was %s: %v, want %v", what, to, want)
	}
}

// A test counts only for the settings that were tried: not when they were removed or replaced while the admin was away. And
// after a provider was removed, the same one set up again knows nobody.
func TestPostgresATestCountsForItsOwnSettings(t *testing.T) {
	c := newCompany(t).live()
	used, err := provider(c.ctx, c.db.Pool(), c.team, true)
	if err != nil || used == nil {
		t.Fatalf("%+v %v", used, err)
	}
	tried := func(p OIDCProvider) error {
		in := companySignIn{Service: c.Service, team: c.team, user: c.owner, test: true, provider: p, person: oidclogin.Person{Subject: "evil", Email: "owner@" + c.domain, EmailVerified: true}}
		_, err := in.finish(c.ctx)
		return err
	}
	removed := *used
	removed.Issuer, removed.ChangedAt = "https://evil.example.test", used.ChangedAt.Add(time.Second)
	c.refused("settings that wait no more", oidclogin.ErrExpired, tried(removed))
	c.is(false, "the removed settings know the owner", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE team_id=$1 AND issuer=$2)`, c.team, removed.Issuer)

	email := "lisa@" + c.domain
	c.invite(email)
	c.person("lisa", email)
	if out, err := c.signIn(""); err != nil || out.Session == nil {
		t.Fatalf("lisa: %+v %v", out, err)
	}
	if _, err := c.RemoveOIDC(c.ctx, c.owner, c.team); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SaveOIDC(c.ctx, c.owner, c.team, c.settings()); err != nil {
		t.Fatal(err)
	}
	c.person("owner", "owner@"+c.domain)
	if out, err := c.test(); err != nil || out.State != StateTested {
		t.Fatalf("set up again: %+v %v", out, err)
	}
	c.person("lisa", email)
	c.first("the provider was removed and set up again", email)
}

// The account a provider makes is that provider's to open, only until its person signs in on the usual page; until then
// nothing that waits elsewhere for the address is open to it.
func TestPostgresAnAccountTheCompanyMade(t *testing.T) {
	c := newCompany(t).live()
	email := "lisa@" + c.domain
	c.invite(email)
	boss := c.account("company_boss_"+c.x, "boss"+c.x+"@else.test", true)
	other := "other-" + c.x
	c.newTeam(other, boss)
	c.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) VALUES($1,$2,$3,$4,now()+interval '1 day','member')`, "elsewhere_"+c.x, other, email, boss)
	c.person("lisa", email)
	out, err := c.signIn("")
	if err != nil || out.Session == nil {
		t.Fatalf("lisa: %+v %v", out, err)
	}
	lisa := out.Session.UserID
	r, w := httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder()
	c.company.Auth.SetSessionCookies(w, *out.Session)
	for _, cookie := range w.Result().Cookies() {
		r.AddCookie(cookie)
	}
	if user, _, err := c.company.Auth.AuthenticateRequest(c.ctx, r); err != nil || user.ID != lisa || user.EmailVerified {
		t.Fatalf("lisa's session: %+v %v", user, err)
	}
	accept := func() error {
		_, err := teams.NewService(c.db).Accept(c.ctx, lisa, "elsewhere_"+c.x, teams.AcceptRequest{OperationID: "accept-" + c.x})
		return err
	}
	c.refused("another team's invitation, before the mailbox is proved", teams.ErrForbidden, accept())
	if again, err := c.signIn(""); err != nil || again.Session == nil || again.Session.UserID != lisa {
		t.Fatalf("the company opens the account it made: %+v %v", again, err)
	}
	// The team lost the domain: the company opens it no more.
	c.exec(`UPDATE paperboat.users SET primary_email=$2 WHERE id=$1`, lisa, "lisa"+c.x+"@else.test")
	_, err = c.signIn("")
	c.refused("an account that moved to another domain", ErrNotCompanyAddress, err)
	c.exec(`UPDATE paperboat.users SET primary_email=$2 WHERE id=$1`, lisa, email)
	// Its person signed in on the usual page (auth.claimAccountTx): it is theirs.
	c.exec(`UPDATE paperboat.users SET made_by_company=NULL,email_verified=true WHERE id=$1`, lisa)
	c.first("the person's own account now", email)
	if out, err = c.signIn(lisa); err != nil || out.State != StateSignedIn {
		t.Fatalf("lisa, signed in herself: %+v %v", out, err)
	}
	if err = accept(); err != nil {
		t.Fatalf("her own invitation: %v", err)
	}
}

// An account that another company made is not connected while only that company opened it: it would bring its admin into this team.
func TestPostgresAnotherCompanysAccountWaitsForItsPerson(t *testing.T) {
	c := newCompany(t).live()
	email := "bob" + c.x + "@else.test"
	bob := c.account("company_bob_"+c.x, email, false)
	c.exec(`UPDATE paperboat.users SET made_by_company='another-team' WHERE id=$1`, bob)
	c.exec(`UPDATE paperboat.teams SET allow_private_accounts=true WHERE team_id=$1`, c.team)
	c.member(c.team, bob, "member")
	c.person("bob", "bob@"+c.domain)
	var first *AccountFirstError
	if out, err := c.signIn(bob); !errors.As(err, &first) || first.Email != email {
		t.Fatalf("with the other company's account open: %+v %v", out, err)
	}
	c.is(false, "the account is connected", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE account_id=$1)`, bob)
	c.exec(`UPDATE paperboat.users SET made_by_company=NULL,email_verified=true WHERE id=$1`, bob)
	if out, err := c.signIn(bob); err != nil || out.State != StateSignedIn {
		t.Fatalf("after bob's own sign-in: %+v %v", out, err)
	}
}

// A new app at the same Entra tenant knows everybody by another subject: people connect again, and nobody is locked out.
func TestPostgresAnotherAppAtTheSameProvider(t *testing.T) {
	c := newCompany(t).live()
	anna := c.account("company_anna_"+c.x, "anna@"+c.domain, true)
	c.member(c.team, anna, "member")
	c.person("old-app-anna", "anna@"+c.domain)
	if _, err := c.signIn(anna); err != nil {
		t.Fatal(err)
	}
	in := c.settings()
	in.ClientID = "second-app"
	if _, err := c.SaveOIDC(c.ctx, c.owner, c.team, in); err != nil {
		t.Fatal(err)
	}
	c.person("owner-2", "owner@"+c.domain)
	c.issuer.Claims["aud"] = "second-app"
	if out, err := c.test(); err != nil || out.State != StateTested {
		t.Fatalf("test: %+v %v", out, err)
	}
	c.person("new-app-anna", "anna@"+c.domain)
	c.issuer.Claims["aud"] = "second-app"
	c.first("anna, signed out", "anna@"+c.domain)
	if out, err := c.signIn(anna); err != nil || out.State != StateSignedIn {
		t.Fatalf("anna: %+v %v", out, err)
	}
	// Okta, Google and Keycloak name a person the same in every app: the admin who tests is known already.
	in.ClientID = "third-app"
	if _, err := c.SaveOIDC(c.ctx, c.owner, c.team, in); err != nil {
		t.Fatal(err)
	}
	c.person("owner-2", "owner@"+c.domain)
	c.issuer.Claims["aud"] = "third-app"
	if out, err := c.test(); err != nil || out.State != StateTested {
		t.Fatalf("test with the same subject: %+v %v", out, err)
	}
	c.is(true, "the admin is connected, nobody else", `SELECT array_agg(account_id)=ARRAY[$2] FROM paperboat.team_company_identities WHERE team_id=$1`, c.team, c.owner)
	c.person("new-app-anna", "anna@"+c.domain)
	c.issuer.Claims["aud"] = "third-app"
	if out, err := c.signIn(anna); err != nil || out.State != StateSignedIn {
		t.Fatalf("anna, same subject: %+v %v", out, err)
	}
}

// Who has no access gets no account, no session, and is not sent to the company when they are known.
func TestPostgresCompanySignInIsForMembersAndInvited(t *testing.T) {
	c := newCompany(t).live()
	email := "new" + c.x + "@" + c.domain
	c.person("new", email)
	_, err := c.signIn("")
	c.refused("nobody invited them", ErrNoAccess, err)
	c.is(false, "an account was made", `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE primary_email=$1)`, email)
	stranger := c.account("company_stranger_"+c.x, "stranger"+c.x+"@else.test", true)
	if e, err := c.Entrance(c.ctx, c.team, stranger, ""); err != nil || e.Next != NextNoAccess {
		t.Fatalf("a stranger: %+v %v", e, err)
	}
	_, _, err = c.StartCompanySignIn(c.ctx, c.team, AccountThis, stranger, "")
	c.refused("a stranger is sent to the company", ErrNoAccess, err)

	c.invite(email)
	out, err := c.signIn("")
	if err != nil || out.State != StateSignedIn || out.Session == nil {
		t.Fatalf("invited: %+v %v", out, err)
	}
	c.is(true, "member with a counted sign-in", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active AND sso_verified_at>now()-interval '1 minute')`, c.team, out.Session.UserID)
	again, err := c.signIn("")
	if err != nil || again.Session.UserID != out.Session.UserID {
		t.Fatalf("the same person got another account: %+v %v", again, err)
	}
	// Removed: the account stays theirs, the team is closed, and the company no longer opens the account.
	if err = teams.MembershipTx(c.ctx, c.db, func(ctx context.Context, tx *db.Tx) error {
		return teams.RemoveMemberTx(ctx, tx, c.team, out.Session.UserID)
	}); err != nil {
		t.Fatal(err)
	}
	c.first("removed from the team", email)
	_, err = c.signIn(out.Session.UserID)
	c.refused("removed, with their account open", ErrNoAccess, err)
	c.is(true, "their account", `SELECT status='active' FROM paperboat.users WHERE id=$1`, out.Session.UserID)

	// "Join on first sign-in" takes everybody from the company.
	jit := true
	if _, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{JIT: &jit}); err != nil {
		t.Fatal(err)
	}
	c.person("jit", "jit"+c.x+"@"+c.domain)
	if out, err = c.signIn(""); err != nil || out.State != StateSignedIn {
		t.Fatalf("join on first sign-in: %+v %v", out, err)
	}
	c.is(true, "joined", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active)`, c.team, out.Session.UserID)
}

// Whom the company turned off over SCIM gets no account and no seat by signing in, and is told why.
func TestPostgresCompanySignInOfSomebodyTurnedOff(t *testing.T) {
	c := newCompany(t).live()
	seats := c.seats.(*fakeSeats)
	c.exec(`UPDATE paperboat.teams SET sso_jit=true WHERE team_id=$1`, c.team)
	c.exec(`INSERT INTO paperboat.team_scim(team_id) VALUES($1)`, c.team)
	listed := func(id, email string, active bool) {
		c.exec(`INSERT INTO paperboat.team_scim_users(team_id,id,user_name,email,active,attributes) VALUES($1,$2,$2,$3,$4,'{}')`, c.team, id, email, active)
	}
	email := "off" + c.x + "@" + c.domain
	listed("off", email, false)
	c.person("off", email)
	_, err := c.signIn("")
	c.refused("turned off, without an account", ErrAccessOff, err)
	c.is(false, "an account was made", `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE primary_email=$1)`, email)
	c.is(true, "the log says why", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_log WHERE team_id=$1 AND subject=$2 AND NOT ok AND answer=$3)`, c.team, email, ErrAccessOff.Error())

	account := c.account("company_off_"+c.x, email, true)
	if e, err := c.Entrance(c.ctx, c.team, account, ""); err != nil || e.Next != NextAccessOff {
		t.Fatalf("the page: %+v %v", e, err)
	}
	_, _, err = c.StartCompanySignIn(c.ctx, c.team, AccountThis, account, "")
	c.refused("turned off, with an account", ErrAccessOff, err)

	// Asked for over SAML, or turned off since: the request ends, and nothing is bought.
	c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id) VALUES($1,$2)`, c.team, account)
	c.refused("the request", ErrAccessOff, c.join(c.ctx, joinRequest{team: c.team, account: account, owner: c.owner}))
	c.is(false, "the request is left", `SELECT EXISTS(SELECT 1 FROM paperboat.team_jit_requests WHERE team_id=$1)`, c.team)
	c.is(false, "a membership was made", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active)`, c.team, account)
	if len(seats.calls) != 0 {
		t.Fatalf("seats were bought: %v", seats.calls)
	}

	// Listed a second time as active, they come in.
	listed("on", email, true)
	if out, err := c.signIn(account); err != nil || out.State != StateSignedIn {
		t.Fatalf("active again: %+v %v", out, err)
	}
	c.has(account, "member")
}

// Somebody the company deleted there is out like somebody it turned off, also where it deletes them long after that, until it
// names them again, an admin invites them, or the sync is turned off.
func TestPostgresCompanySignInOfSomebodyDeleted(t *testing.T) {
	c := newCompany(t).live()
	c.exec(`UPDATE paperboat.teams SET sso_jit=true WHERE team_id=$1`, c.team)
	c.ConfigureSCIM("https://api.example.test")
	f := &scimFixture{t: t, store: c.db, s: c.Service, team: c.team, owner: c.owner, domain: c.domain, x: c.x}
	var err error
	if f.server, err = c.SCIMHandler(SCIMLimits{Failures: ratelimit.New(60, 5, 100), Requests: ratelimit.New(60000, 10000, 100), Address: func(*http.Request) string { return "client" }}); err != nil {
		t.Fatal(err)
	}
	made, err := c.CreateSCIMToken(c.ctx, c.owner, c.team)
	if err != nil {
		t.Fatal(err)
	}
	f.token = made.Token

	email := "gone" + c.x + "@" + c.domain
	id := f.user(email)
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"replace","value":{"active":false}}`))
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"replace","value":{"userName":"0a21`+email+`","emails":[{"primary":true,"type":"work","value":"0a21`+email+`"}]}}`)) // as Entra renames whom it deletes
	f.want(204, "DELETE", "/Users/"+id, "")
	f.want(404, "GET", "/Users/"+id, "")
	c.person("gone", email)
	_, err = c.signIn("")
	c.refused("turned off and deleted, without an account", ErrAccessOff, err)
	c.is(false, "an account was made", `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE primary_email=$1)`, email)
	account := c.account("company_gone_"+c.x, email, true)
	out := func(when string) {
		t.Helper()
		c.has(account, "")
		if e, err := c.Entrance(c.ctx, c.team, account, ""); err != nil || e.Next != NextAccessOff {
			t.Fatalf("%s, the page: %+v %v", when, e, err)
		}
		c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id) VALUES($1,$2)`, c.team, account)
		c.refused(when+", a request that waits", ErrAccessOff, c.join(c.ctx, joinRequest{team: c.team, account: account, owner: c.owner}))
	}
	comes := func(when string) {
		t.Helper()
		if out, err := c.signIn(account); err != nil || out.State != StateSignedIn {
			t.Fatalf("%s: %+v %v", when, out, err)
		}
		c.has(account, "member")
	}
	out("turned off and deleted")
	id = f.user(email)
	comes("named again")
	f.want(204, "DELETE", "/Users/"+id, "")
	out("deleted at once")
	c.invite(email)
	comes("invited by hand")
	if err = c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, c.team); err != nil {
			return err
		}
		return teams.RemoveMemberTx(ctx, tx, c.team, account)
	}); err != nil {
		t.Fatal(err)
	}
	out("removed again")

	// Who deletes their own account stays out as well.
	own := "own" + c.x + "@" + c.domain
	f.want(204, "DELETE", "/Users/"+f.user(own), "")
	c.is(false, "the address is kept", `SELECT EXISTS(SELECT 1 FROM paperboat.team_directory_removed WHERE team_id=$1 AND position(convert_to($2,'UTF8') IN address)>0)`, c.team, own)
	user := auth.User{ID: c.account("company_own_"+c.x, own, true), PrimaryEmail: own, Status: "active"}
	deletion := accountdeletion.New(c.db, usermachines.New(c.db, audit.NewWriter(c.db), usermachines.Policy{}, nil), config.TransactionalMail{ConsoleOrigin: "https://console.example.test"})
	if err = deletion.Delete(c.ctx, user, time.Now(), own); err != nil {
		t.Fatal(err)
	}
	c.person("own", own)
	_, err = c.signIn("")
	c.refused("deleted there and here", ErrAccessOff, err)
	c.person("gone", email)

	// However many are deleted after them, they stay out; a provider that deletes without end adds nobody new.
	kept := maxRemoved
	t.Cleanup(func() { maxRemoved = kept })
	later := []string{f.user("later-a" + c.x + "@" + c.domain), f.user("later-b" + c.x + "@" + c.domain)}
	maxRemoved = 1
	for _, id := range later {
		f.want(204, "DELETE", "/Users/"+id, "")
	}
	out("deleted before others")
	next := "next" + c.x + "@" + c.domain
	f.want(403, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"`+next+`","emails":[{"primary":true,"type":"work","value":"`+next+`"}],"active":true}`)

	if _, err = c.StopSCIM(c.ctx, c.owner, c.team); err != nil {
		t.Fatal(err)
	}
	comes("the sync is off")
}

// With "Only people in mapped groups" on, joining on first sign-in takes nobody whom the directory does not want in the team.
func TestPostgresJoinOnFirstSignInFollowsTheDirectory(t *testing.T) {
	c := newCompany(t).live()
	seats := c.seats.(*fakeSeats)
	c.exec(`UPDATE paperboat.teams SET sso_jit=true,directory_mapped_only=true WHERE team_id=$1`, c.team)
	c.exec(`INSERT INTO paperboat.team_scim(team_id) VALUES($1)`, c.team)
	email := "anna" + c.x + "@" + c.domain
	c.exec(`INSERT INTO paperboat.team_scim_users(team_id,id,user_name,email,active,attributes) VALUES($1,'anna','anna',$2,true,'{}')`, c.team, email)
	anna := c.account("company_anna_"+c.x, email, true)
	c.person("anna", email)
	_, err := c.signIn(anna)
	c.refused("in no mapped group", ErrNoAccess, err)
	c.person("new", "new"+c.x+"@"+c.domain)
	_, err = c.signIn("")
	c.refused("not in the directory", ErrNoAccess, err)
	c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id) VALUES($1,$2)`, c.team, anna)
	c.refused("the request", ErrNoAccess, c.join(c.ctx, joinRequest{team: c.team, account: anna, owner: c.owner}))
	if len(seats.calls) != 0 {
		t.Fatalf("seats were bought: %v", seats.calls)
	}
	c.exec(`INSERT INTO paperboat.team_scim_groups(team_id,id,name) VALUES($1,'g','G')`, c.team)
	c.exec(`INSERT INTO paperboat.team_scim_members(team_id,group_id,user_id) VALUES($1,'g','anna')`, c.team)
	c.exec(`INSERT INTO paperboat.team_directory_group_roles(team_id,group_id,role) VALUES($1,'g','member')`, c.team)
	c.person("anna", email)
	if out, err := c.signIn(anna); err != nil || out.State != StateSignedIn {
		t.Fatalf("in a mapped group: %+v %v", out, err)
	}
	c.has(anna, "member")
}

// A team whose card is declined waits with its joins; everybody else's go on, and its own once the card works.
func TestPostgresADeclinedCardKeepsNobodyElseOut(t *testing.T) {
	c := newCompany(t)
	seats := c.seats.(*fakeSeats)
	seats.declined = c.team
	other, late := "company-other-"+c.x, "company_late_"+c.x
	c.newTeam(other, c.owner)
	c.exec(`UPDATE paperboat.teams SET sso_jit=true WHERE team_id=ANY($1)`, []string{c.team, other})
	c.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) SELECT 'declined_'||i||$1,'declined_'||i||$1,'declined'||i||'@'||$2,'active',true FROM generate_series(1,25) i`, c.x, c.domain)
	c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id,created_at) SELECT $1,'declined_'||i||$2,'2000-01-01' FROM generate_series(1,25) i`, c.team, c.x)
	c.account(late, "late@"+c.domain, true)
	c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id,created_at) VALUES($1,$2,'2000-01-02')`, other, late)
	if err := c.processJIT(c.ctx); !errors.Is(err, errDeclined) {
		t.Fatalf("a declined card: %v", err)
	}
	c.is(true, "the other team's person joined", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active)`, other, late)
	c.is(true, "all of the team's requests wait", `SELECT count(*)=25 AND bool_and(retry_after>now()) FROM paperboat.team_jit_requests WHERE team_id=$1`, c.team)
	asked := func() (n int) {
		for _, quantity := range seats.calls {
			if quantity == 2 {
				n++
			}
		}
		return n
	}
	if n := asked(); n != 2 { // once for each team
		t.Fatalf("%d purchases: %v", n, seats.calls)
	}
	if err := c.processJIT(c.ctx); err != nil {
		t.Fatalf("while it waits: %v", err)
	}
	seats.declined = ""
	c.exec(`UPDATE paperboat.team_jit_requests SET retry_after=now() WHERE team_id=$1`, c.team)
	for range 2 {
		if err := c.processJIT(c.ctx); err != nil {
			t.Fatal(err)
		}
	}
	c.is(true, "they joined", `SELECT count(*)=26 FROM paperboat.team_members WHERE team_id=$1 AND active`, c.team)
}

// People who sign in at the same moment each have a seat of their own.
func TestPostgresJoinsAtOnceHaveASeatEach(t *testing.T) {
	c := newCompany(t)
	c.exec(`UPDATE paperboat.teams SET sso_jit=true WHERE team_id=$1`, c.team)
	c.exec(`UPDATE paperboat.billing_workspaces SET quantity=1 WHERE team_id=$1`, c.team)
	const n = 3
	done := make(chan error, n)
	for i := range n {
		account := c.account(fmt.Sprintf("company_once_%d_%s", i, c.x), fmt.Sprintf("once%d@%s", i, c.domain), true)
		c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id) VALUES($1,$2)`, c.team, account)
		go func() { done <- c.join(c.ctx, joinRequest{team: c.team, account: account, owner: c.owner}) }()
	}
	for range n {
		if err := <-done; err != nil && !errors.Is(err, teams.ErrSeatRequired) { // then the worker tries again
			t.Error(err)
		}
	}
	if err := c.processJIT(c.ctx); err != nil {
		t.Fatal(err)
	}
	c.is(true, "a seat for each of the four", `SELECT quantity=4 AND (SELECT count(*) FROM paperboat.team_members m WHERE m.team_id=$1 AND m.active)=4 FROM paperboat.billing_workspaces WHERE team_id=$1`, c.team)
}

// A private account joins only where the team allows it, and the company never opens it.
func TestPostgresCompanyPrivateAccounts(t *testing.T) {
	c := newCompany(t).live()
	email := "p" + c.x + "@" + c.domain
	private := c.account("company_private_"+c.x, "p"+c.x+"@else.test", true)
	id := c.invite(email)
	if e, err := c.Entrance(c.ctx, c.team, private, id); err != nil || e.Next != NextWorkOnly {
		t.Fatalf("private accounts are off: %+v %v", e, err)
	}
	_, _, err := c.StartCompanySignIn(c.ctx, c.team, AccountThis, private, id)
	c.refused("start with a private account", ErrWorkOnly, err)
	on, off := true, false
	if _, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{AllowPrivateAccounts: &on}); err != nil {
		t.Fatal(err)
	}
	if e, err := c.Entrance(c.ctx, c.team, private, id); err != nil || e.Next != NextChoose || e.Email != "p"+c.x+"@else.test" {
		t.Fatalf("asked once: %+v %v", e, err)
	}
	begin := func() {
		t.Helper()
		address, browser, err := c.StartCompanySignIn(c.ctx, c.team, AccountThis, private, id)
		if err = c.travel(address, browser, err); err != nil {
			t.Fatal(err)
		}
		c.person("private", email)
	}
	// The setting is read again at the end.
	begin()
	c.exec(`UPDATE paperboat.teams SET allow_private_accounts=false WHERE team_id=$1`, c.team)
	_, err = c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, private)
	c.refused("switched off meanwhile", ErrWorkOnly, err)
	c.exec(`UPDATE paperboat.teams SET allow_private_accounts=true WHERE team_id=$1`, c.team)
	begin()
	out, err := c.FinishCompanySignIn(c.ctx, c.team, "code", c.state, c.browser, private)
	if err != nil || out.State != StateSignedIn || out.Session != nil {
		t.Fatalf("joined with the private account: %+v %v", out, err)
	}
	c.is(true, "member", `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active)`, c.team, private)
	c.first("the company opens a private account", "")
	if err = c.guard(private); err != nil {
		t.Fatal(err)
	}
	// An invitation to the private address itself, from before that account existed, is theirs too.
	guest := c.account("company_guest_"+c.x, "guest"+c.x+"@else.test", true)
	c.invite("guest" + c.x + "@else.test")
	c.person("guest", "guest@"+c.domain)
	if out, err = c.signIn(guest); err != nil || out.State != StateSignedIn {
		t.Fatalf("invited at the private address: %+v %v", out, err)
	}
	c.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, c.team, guest)
	// Turning it off shows who loses access, and ends it.
	yes := true
	c.exec(`UPDATE paperboat.teams SET sso_required=true WHERE team_id=$1`, c.team)
	_, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{AllowPrivateAccounts: &off})
	var review *ReviewRequired
	if !errors.As(err, &review) || len(review.Members) != 1 || review.Members[0].AccountID != private {
		t.Fatalf("review: %+v %v", review, err)
	}
	_, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{AllowPrivateAccounts: &off, Confirm: "something else"})
	if !errors.As(err, &review) {
		t.Fatalf("a wrong confirmation: %v", err)
	}
	if _, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{AllowPrivateAccounts: &off, Confirm: review.Digest}); err != nil {
		t.Fatal(err)
	}
	c.refused("after turning it off", teams.ErrSSORequired, c.guard(private))
	c.exec(`UPDATE paperboat.teams SET sso_required=false,allow_private_accounts=true WHERE team_id=$1`, c.team)
	_, err = c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{AllowPrivateAccounts: &off, Required: &yes})
	c.refused("two reviews at once", ErrOneReviewAtATime, err)
}

// A trip works once, in the browser and for the account and the team that began it.
func TestPostgresCompanyTripIsBound(t *testing.T) {
	c := newCompany(t).live()
	other := c.account("company_other_"+c.x, "other@"+c.domain, true)
	c.member(c.team, other, "member")
	begin := func() {
		t.Helper()
		address, browser, err := c.StartCompanySignIn(c.ctx, c.team, AccountThis, c.owner, "")
		if err = c.travel(address, browser, err); err != nil {
			t.Fatal(err)
		}
		c.person("owner", "owner@"+c.domain)
	}
	finish := func(team, state, browser, user string) error {
		_, err := c.FinishCompanySignIn(c.ctx, team, "code", state, browser, user)
		return err
	}
	begin()
	c.refused("another browser", oidclogin.ErrExpired, finish(c.team, c.state, "another", c.owner))
	c.refused("used once", oidclogin.ErrExpired, finish(c.team, c.state, c.browser, c.owner))
	begin()
	c.refused("another account is open now", oidclogin.ErrExpired, finish(c.team, c.state, c.browser, other))
	begin()
	c.refused("nobody is signed in now", oidclogin.ErrExpired, finish(c.team, c.state, c.browser, ""))
	begin()
	c.refused("another team", oidclogin.ErrExpired, finish("company-elsewhere", c.state, c.browser, c.owner))
	begin()
	c.issuer.Nonce = "another sign-in"
	c.refused("another nonce", oidclogin.ErrRefused, finish(c.team, c.state, c.browser, c.owner))
	begin()
	c.issuer.Challenge = "another verifier"
	c.refused("a stolen code", oidclogin.ErrRefused, finish(c.team, c.state, c.browser, c.owner))
	begin()
	c.exec(`UPDATE paperboat.sign_in_provider_trips SET expires_at=now() WHERE team_id=$1`, c.team)
	c.refused("too late", oidclogin.ErrExpired, finish(c.team, c.state, c.browser, c.owner))
	begin()
	if err := finish(c.team, c.state, c.browser, c.owner); err != nil {
		t.Fatal(err)
	}
}

// The provider does not answer: the owner and exempt members still get in. A deleted team gives everything up.
func TestPostgresCompanyOutageAndEnd(t *testing.T) {
	c := newCompany(t).live()
	exempt, member := c.account("company_exempt_"+c.x, "exempt@"+c.domain, true), c.account("company_member_"+c.x, "member@"+c.domain, true)
	c.member(c.team, exempt, "member")
	c.member(c.team, member, "member")
	if _, err := c.SetExempt(c.ctx, c.owner, c.team, exempt, true); err != nil {
		t.Fatal(err)
	}
	c.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=86400 WHERE team_id=$1`, c.team)
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=NULL WHERE team_id=$1`, c.team)
	c.issuer.Close()
	c.person("member", "member@"+c.domain)
	if _, err := c.signIn(""); err == nil {
		t.Fatal("signed in without the provider")
	}
	for account, want := range map[string]error{c.owner: nil, exempt: nil, member: teams.ErrSSORequired} {
		if err := c.guard(account); !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", account, err, want)
		}
	}
	if err := teams.MembershipTx(c.ctx, c.db, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		return teams.DeleteTeamTx(ctx, tx, c.team)
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"team_sso_domains", "team_domain_proofs", "team_oidc_providers", "team_company_identities", "team_agents"} {
		c.is(false, table, `SELECT EXISTS(SELECT 1 FROM paperboat.`+table+` WHERE team_id=$1)`, c.team)
	}
}

// Before Require SSO is turned on its review lists the members' tokens and agents that wait for an approval then: not the
// owner's, not one made after a company sign-in, not an ended one. One more than was reviewed is reviewed again.
func TestPostgresRequireSSOReviewListsTokensAndAgents(t *testing.T) {
	c := newCompany(t).live()
	member := c.account("company_member_"+c.x, "member@"+c.domain, true)
	c.member(c.team, member, "member")
	token := func(id, account, more string) {
		c.exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,permissions,created_at,expires_at,sso_approved_at,revoked_at,revoked_by)
 SELECT $1,$2,$3,'ci-'||$1,sha256(convert_to($1,'UTF8')),'[]','{}',now(),now()+interval '1 day',CASE WHEN $4='approved' THEN now() END,CASE WHEN $4='revoked' THEN now() END,CASE WHEN $4='revoked' THEN $2 END`, id+c.x, account, c.team, more)
	}
	token("waits", member, "")
	token("approved", member, "approved")
	token("revoked", member, "revoked")
	token("owners", c.owner, "")
	c.exec(`INSERT INTO paperboat.mcp_authorizations(consent_id,user_id,subject,client_id,client_name) VALUES('agent'||$1,$2,'subject','client','Editor')`, c.x, member)
	on := true
	ask := func(confirm string) *ReviewRequired {
		t.Helper()
		_, err := c.UpdateSSO(c.ctx, c.owner, c.team, SSOSettings{Required: &on, Confirm: confirm})
		var review *ReviewRequired
		if err != nil && !errors.As(err, &review) {
			t.Fatal(err)
		}
		return review
	}
	review := ask("")
	if review == nil || len(review.Access) != 2 || review.Access[0].Kind != "token" || review.Access[0].ID != "waits"+c.x || review.Access[1].Kind != "agent" || review.Access[1].Name != "Editor" || review.Access[1].AccountID != member {
		t.Fatalf("review = %+v", review)
	}
	token("later", member, "")
	if again := ask(review.Digest); again == nil || len(again.Access) != 3 {
		t.Fatalf("a token nobody reviewed: %+v", again)
	} else if ask(again.Digest) != nil {
		t.Fatal("the reviewed change was refused")
	}
}

// The team's page says when nothing is due, and a SAML team's people go to its organization at the hosted sign-in.
func TestPostgresEntranceAfterTheSignIn(t *testing.T) {
	c := newCompany(t).live()
	member := c.account("company_member_"+c.x, "member@"+c.domain, true)
	next := func(what, want string) {
		t.Helper()
		if e, err := c.Entrance(c.ctx, c.team, member, ""); err != nil || e.Next != want {
			t.Fatalf("%s: %+v %v, want %s", what, e, err, want)
		}
	}
	c.exec(`INSERT INTO paperboat.team_jit_requests(team_id,account_id) VALUES($1,$2)`, c.team, member)
	next("the seat is being bought", StateJoining)
	c.exec(`DELETE FROM paperboat.team_jit_requests WHERE team_id=$1`, c.team)
	c.member(c.team, member, "member")
	next("a member", NextSignIn)
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, c.team, member)
	next("signed in", StateSignedIn)
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '31 days' WHERE team_id=$1 AND account_id=$2`, c.team, member)
	next("ran out", NextSignIn)

	if org, err := c.SAMLOrganization(c.ctx, c.team); err != nil || org != "" {
		t.Fatalf("an OIDC team: %q %v", org, err)
	}
	c.exec(`DELETE FROM paperboat.team_oidc_providers WHERE team_id=$1`, c.team)
	_, err := c.SAMLOrganization(c.ctx, c.team)
	c.refused("no company sign-in", ErrNoCompanyProvider, err)
	c.exec(`UPDATE paperboat.teams SET workos_organization_id=$2 WHERE team_id=$1`, c.team, "org_saml_"+c.x)
	c.exec(`INSERT INTO paperboat.team_identity_state(team_id,connections) VALUES($1,'[{"id":"conn_1","state":"active"}]') ON CONFLICT (team_id) DO UPDATE SET connections=EXCLUDED.connections`, c.team)
	if org, err := c.SAMLOrganization(c.ctx, c.team); err != nil || org != "org_saml_"+c.x {
		t.Fatalf("a SAML team: %q %v", org, err)
	}
}

// A work address finds the team only while its company sign-in works; every other domain gets one answer.
func TestPostgresAWorkAddressFindsItsTeam(t *testing.T) {
	c := newCompany(t)
	none := func(what, domain string) {
		t.Helper()
		team, err := c.TeamOfDomain(c.ctx, domain)
		if c.refused(what, ErrNoDomainSignIn, err); team != "" {
			t.Fatalf("%s: gives away %q", what, team)
		}
	}
	found := func(what, domain string) {
		t.Helper()
		if team, err := c.TeamOfDomain(c.ctx, domain); err != nil || team != c.team {
			t.Fatalf("%s: %q %v, want %s", what, team, err, c.team)
		}
	}
	none("unknown", c.domain)
	c.live()
	found("OpenID Connect", c.domain)
	found("mixed case", strings.ToUpper(c.domain))
	for _, wrong := range []string{"", "acme", "ana@" + c.domain, "192.0.2.1", "a b.test", strings.Repeat("a.", 130) + "test"} {
		_, err := c.TeamOfDomain(c.ctx, wrong)
		c.refused("invalid "+wrong, ErrDomain, err)
	}
	c.exec(`UPDATE paperboat.team_sso_domains SET source='workos' WHERE team_id=$1`, c.team)
	none("the team's own provider without the DNS record", c.domain)

	c.exec(`UPDATE paperboat.team_oidc_providers SET live=false WHERE team_id=$1`, c.team)
	none("a provider that waits for its test", c.domain)
	c.exec(`INSERT INTO paperboat.team_identity_state(team_id,connections) VALUES($1,'[{"id":"conn_1","state":"active"}]') ON CONFLICT (team_id) DO UPDATE SET connections=EXCLUDED.connections`, c.team)
	none("SAML without an organization to go to", c.domain)
	c.exec(`UPDATE paperboat.teams SET workos_organization_id=$2 WHERE team_id=$1`, c.team, "org_saml_"+c.x)
	found("SAML", c.domain)
	c.exec(`UPDATE paperboat.team_sso_domains SET source='dns' WHERE team_id=$1`, c.team)
	found("SAML with the team's DNS record", c.domain)
	c.exec(`UPDATE paperboat.team_identity_state SET connections='[{"id":"conn_1","state":"inactive"}]' WHERE team_id=$1`, c.team)
	none("SAML turned off", c.domain)
}

// A SAML connection is set up, replaced or removed at WorkOS: the owner hears of each once, with who last opened its setup page.
func TestPostgresSAMLConnectionNotices(t *testing.T) {
	c := newCompany(t)
	t.Cleanup(mailtest.On(t, c.db))
	fake := c.workos.(*fakeWorkOS)
	c.exec(`UPDATE paperboat.teams SET workos_organization_id=$2 WHERE team_id=$1`, c.team, fake.org)
	sync := func(connections ...Connection) {
		t.Helper()
		fake.state = OrganizationState{Connections: connections}
		if err := c.Reconcile(c.ctx, c.team); err != nil {
			t.Fatal(err)
		}
	}
	mails := func(what, text string, want int) {
		t.Helper()
		var n int
		if err := c.db.SQL().QueryRowContext(c.ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to'->>0=$1 AND payload->>'subject'='Paperboat: The company sign-in of Acme was '||$2 AND payload->>'text' LIKE '%'||$3||'%'`, "owner@"+c.domain, what, text).Scan(&n); err != nil || n != want {
			t.Fatalf("%d mails that it was %s (%v), want %d", n, what, err, want)
		}
	}
	first, second := Connection{ID: "conn_1", State: "active"}, Connection{ID: "conn_2", State: "active"}
	sync(Connection{ID: "conn_1", State: "inactive"})
	mails("set up", "", 0)
	sync(first)
	sync(first)
	mails("set up", "It was done on the SAML setup page. If", 1)
	if err := c.Service.record(c.ctx, c.owner, c.team, "sso.setup_opened", map[string]any{"intent": "sso"}); err != nil {
		t.Fatal(err)
	}
	admin := c.account("company_admin_"+c.x, "admin@"+c.domain, true)
	if err := c.Service.record(c.ctx, admin, c.team, "sso.setup_opened", map[string]any{"intent": "domain_verification"}); err != nil {
		t.Fatal(err)
	}
	sync(second)
	mails("changed", "last opened by owner@"+c.domain, 1)
	sync()
	sync()
	mails("removed", "last opened by owner@"+c.domain, 1)
}
