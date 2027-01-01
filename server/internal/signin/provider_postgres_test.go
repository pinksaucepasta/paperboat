package signin

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func (s *Service) provider(t *testing.T, ctx context.Context, f *oidclogintest.Issuer, trusts, registrations bool) Provider {
	t.Helper()
	s.OIDC.HTTP = f.Client()
	secret := "client secret"
	p, err := s.AddProvider(ctx, "operator_test", ProviderInput{Name: "Company", Issuer: f.URL, ClientID: "client", ClientSecret: &secret, On: true, Registrations: registrations, TrustsEmail: trusts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.RemoveProvider(context.Background(), "operator_test", p.ID) })
	if p.CallbackURL != console+"/login/provider/"+p.ID || p.AdminCallbackURL != panel+"/login/provider/"+p.ID || p.SignOutURL != api+"/v1/auth/providers/"+p.ID+"/sign-out" {
		t.Fatalf("addresses to enter: %+v", p)
	}
	return p
}

// startTrip starts one for signing in, or for somebody who proves with the password that they may connect the provider.
func (s *Service) startTrip(ctx context.Context, id, purpose, userID string) (address, browser string, err error) {
	if purpose == PurposeConnect {
		return s.ConnectProvider(ctx, id, userID, Proof{Password: testPassword})
	}
	return s.StartProvider(ctx, id, purpose)
}

// A session alone, which somebody may have stolen, adds no way to sign in.
func TestAddingAWayToSignInNeedsProof(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, _ := s.account(t, ctx)
	if _, err := s.SetupFactor(ctx, Person{UserID: id}, Proof{SignedInAt: time.Now()}); err != ErrWrongCredentials {
		t.Fatalf("an authenticator that would lock the owner out: %v", err)
	}
	secret, _, _ := s.enroll(t, ctx, Person{UserID: id})
	connect := func(proof Proof) error {
		_, _, err := s.ConnectProvider(ctx, p.ID, id, proof)
		return err
	}
	now := time.Now()
	if err := connect(Proof{SignedInAt: now}); err != ErrWrongCredentials {
		t.Fatalf("without the password: %v", err)
	}
	if err := connect(Proof{Password: testPassword, SignedInAt: now}); err != ErrWrongCode {
		t.Fatalf("without a code: %v", err)
	}
	code, _ := credentials.TOTPCode(secret, now)
	if err := connect(Proof{Password: testPassword, Code: code}); err != nil {
		t.Fatalf("with both: %v", err)
	}
	if _, _, err := s.StartProvider(ctx, p.ID, PurposeConnect); err != ErrInvalid {
		t.Fatalf("as an ordinary trip: %v", err)
	}

	// With neither, a sign-in just now is the proof; an authenticator first is no way round it.
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_credentials SET password_hash=NULL WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `DELETE FROM paperboat.user_totp WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	adds := map[string]func(at time.Time) error{
		"a provider": func(at time.Time) error { return connect(Proof{SignedInAt: at}) },
		"a passkey": func(at time.Time) error {
			_, err := s.StartPasskey(ctx, id, Proof{SignedInAt: at})
			return passkeyError(err)
		},
		"an authenticator": func(at time.Time) error {
			_, err := s.SetupFactor(ctx, Person{UserID: id}, Proof{SignedInAt: at})
			return err
		},
	}
	for what, add := range adds {
		for _, old := range []time.Time{{}, now.Add(-recentSignIn - time.Second)} {
			if err := add(old); !errors.Is(err, ErrSignInAgain) {
				t.Errorf("%s with an old sign-in: %v", what, err)
			}
		}
		if err := add(time.Now()); err != nil {
			t.Errorf("%s after a sign-in just now: %v", what, err)
		}
	}
	if err := s.ChangePassword(ctx, id, "", Proof{SignedInAt: now.Add(-time.Hour)}, testPassword); err != ErrSignInAgain {
		t.Errorf("a first password with an old sign-in: %v", err)
	}
	if err := s.ChangePassword(ctx, id, "", Proof{SignedInAt: time.Now()}, testPassword); err != nil {
		t.Errorf("a first password after a sign-in just now: %v", err)
	}
}

// Where passwords are switched off nobody is asked for theirs: it signs in nowhere and cannot be reset.
func TestAPasswordThatIsSwitchedOffIsNoProof(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, _ := s.account(t, ctx)
	s.set(t, func(r *signinrules.Rules) { r.Password = false })
	if m, err := s.Methods(ctx, id); err != nil || m.Password {
		t.Fatalf("the page asks for it: %+v %v", m, err)
	}
	if _, _, err := s.ConnectProvider(ctx, p.ID, id, Proof{SignedInAt: time.Now()}); err != nil {
		t.Fatalf("after a sign-in just now: %v", err)
	}
	if _, _, err := s.ConnectProvider(ctx, p.ID, id, Proof{Password: testPassword}); err != ErrSignInAgain {
		t.Fatalf("with the password and an old sign-in: %v", err)
	}
	if err := s.ChangePassword(ctx, id, "", Proof{Password: testPassword, SignedInAt: time.Now()}, testPassword+" 2"); err != ErrPasswordOff {
		t.Fatalf("a new password nobody can use: %v", err)
	}
}

// trip goes to the provider and returns what comes back: the state, and the cookie of this browser.
func (s *Service) trip(t *testing.T, ctx context.Context, f *oidclogintest.Issuer, id, purpose, userID string) (state, browser string) {
	t.Helper()
	address, browser, err := s.startTrip(ctx, id, purpose, userID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(address)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("nonce") == "" {
		t.Fatalf("PKCE, state and nonce: %q", address)
	}
	f.Challenge, f.Nonce = q.Get("code_challenge"), q.Get("nonce")
	return q.Get("state"), browser
}

func TestAProviderAccountIsKnownByItsSubject(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})

	email := address("oidc")
	f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true, "name": "Lisa"}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, "another browser", ""); err != ErrExpired {
		t.Fatalf("another browser: %v", err)
	}
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrExpired {
		t.Fatalf("a state works once, also after a refusal: %v", err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	f.Nonce = "another nonce"
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); !errors.Is(err, ErrProviderRefused) {
		t.Fatalf("another nonce: %v", err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	first, err := s.FinishProvider(ctx, p.ID, "code", state, browser, "")
	if err != nil || first.State != StateSignedIn {
		t.Fatalf("a new person: %+v %v", first, err)
	}
	// The address at the provider changed: still the same person here.
	f.Claims["email"] = address("renamed")
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	second, err := s.FinishProvider(ctx, p.ID, "code", state, browser, "")
	if err != nil || second.Session.UserID != first.Session.UserID {
		t.Fatalf("the same subject: %+v %v", second, err)
	}
	if err = s.Disconnect(ctx, first.Session.UserID, p.ID); err != ErrLastMethod {
		t.Fatalf("the only way in: %v", err)
	}
}

func TestTheSameAddressIsConnectedOnlyBySignedInPerson(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, email := s.account(t, ctx)
	f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrEmailTaken || out.Session != nil {
		t.Fatalf("%+v %v", out, err)
	}
	// The password connects nothing by itself: the signed-in person does it under Account.
	in, err := s.PasswordSignIn(ctx, email, testPassword)
	if err != nil || in.State != StateSignedIn {
		t.Fatalf("%+v %v", in, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.user_identities WHERE user_id=$1`, id); n != 0 {
		t.Fatal("connected without a yes")
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeConnect, id)
	if _, err = s.FinishProvider(ctx, p.ID, "code", state, browser, id); err != nil {
		t.Fatal(err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil || out.Session.UserID != id {
		t.Fatalf("connected now: %+v %v", out, err)
	}
	// A trusted provider connects at once, but never an account whose own address nobody confirmed: somebody could have made
	// that account to wait for its owner.
	if _, err = s.UpdateProvider(ctx, "operator_test", p.ID, ProviderInput{Name: "Company", Issuer: f.URL, ClientID: "client", On: true, Registrations: true, TrustsEmail: true}); err != nil {
		t.Fatal(err)
	}
	_, other := s.account(t, ctx)
	f.Claims = map[string]any{"sub": "subject-" + other, "email": other}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err = s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrEmailTaken {
		t.Fatalf("an unconfirmed account: %v", err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET email_verified=true WHERE primary_email=$1`, other); err != nil {
		t.Fatal(err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil || out.State != StateSignedIn {
		t.Fatalf("a confirmed account at a trusted provider: %+v %v", out, err)
	}
}

func TestAProviderMakesNoAccountsUnlessItMay(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, false)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})
	email := address("new")
	f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": "true"}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("not allowed: %v", err)
	}
	// An invitation always counts.
	if _, err := s.Invite(ctx, "operator_test", email, "", ""); err != nil {
		t.Fatal(err)
	}
	s.set(t, func(*signinrules.Rules) {})
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil || out.State != StateSignedIn {
		t.Fatalf("invited: %+v %v", out, err)
	}
}

func TestTheAdminLinkOpensThePanelFromAnywhere(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	link := func(reset bool) string {
		t.Helper()
		var address string
		if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			address, _, err = AdminLinkTx(ctx, tx, panel, email, reset)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return token(t, address)
	}
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := operatorauth.GrantTx(ctx, tx, id, "admin")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.operator_accounts SET status='disabled' WHERE user_id=$1`, id)
	})
	s.set(t, func(r *signinrules.Rules) { r.AdminRanges = []string{"198.51.100.0/24"} })
	if _, err := s.Operators.Login(ctx, email, testPassword); !errors.Is(err, operatorauth.ErrAddress) {
		t.Fatalf("the password from outside: %v", err)
	}
	// The console gets no session of the panel, and the link stays good.
	first := link(false)
	if _, err := s.UseLink(ctx, LinkUse{Token: first}); err != ErrForbidden {
		t.Fatalf("from the console's address: %v", err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: first, AdminPanel: true})
	if err != nil || out.Operator == nil || out.Session != nil || out.State != stepFactorSetup {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err = s.Operators.Authenticate(ctx, out.Operator.Token, "", false); !errors.Is(err, operatorauth.ErrInvalid) {
		t.Fatalf("not signed in before the second factor: %v", err)
	}
	enrollment, err := s.Operators.EnrollStart(ctx, out.Operator.Token, out.Operator.CSRF)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := credentials.TOTPCode(enrollment.Secret, time.Now())
	_, full, err := s.Operators.EnrollConfirm(ctx, out.Operator.Token, out.Operator.CSRF, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Operators.Authenticate(ctx, full.Token, "", false); err != nil {
		t.Fatalf("this session works from anywhere: %v", err)
	}
	// One account, one second factor: the console asks for it now too, and the admin cannot turn it off.
	if again, err := s.PasswordSignIn(ctx, email, testPassword); err != nil || again.State != stepFactor {
		t.Fatalf("%+v %v", again, err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_credentials SET locked_until=now()+interval '1 hour' WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if again, err := s.UseLink(ctx, LinkUse{Token: link(false), AdminPanel: true}); err != nil || again.State != stepFactor {
		t.Fatalf("while locked: %+v %v", again, err)
	}
	var locked bool
	if err = s.Store.Pool().QueryRow(ctx, `SELECT locked_until IS NOT NULL FROM paperboat.user_credentials WHERE user_id=$1`, id).Scan(&locked); err != nil || locked {
		t.Fatalf("the link ends the lock: %v %v", locked, err)
	}
	if again, err := s.UseLink(ctx, LinkUse{Token: link(true), AdminPanel: true}); err != nil || again.State != stepFactorSetup {
		t.Fatalf("a lost second factor: %+v %v", again, err)
	}
	if _, err = s.Operators.Authenticate(ctx, out.Operator.Token, "", false); !errors.Is(err, operatorauth.ErrInvalid) {
		t.Fatalf("a sign-in made with the lost factor: %v", err)
	}
	var live int
	if err = s.Store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL`, id).Scan(&live); err != nil || live != 0 {
		t.Fatalf("sessions of the console after it: %d %v", live, err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: "nothing"}); !errors.Is(err, signinlinks.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestAProviderNamesOnlySafeAddresses(t *testing.T) {
	s, ctx := testService(t)
	for _, address := range []string{"http://id.example.test/userinfo", "https://user@id.example.test/userinfo"} {
		f := oidclogintest.New(t)
		f.UserInfo = address
		s.OIDC.HTTP = f.Client()
		if err := s.OIDC.Check(ctx, f.URL); !errors.Is(err, oidclogin.ErrUnreachable) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

func (s *Service) admin(t *testing.T, ctx context.Context) (userID, operatorID string) {
	t.Helper()
	userID, _ = s.account(t, ctx)
	return userID, s.grant(t, ctx, userID)
}

// grant makes the account an admin for this test.
func (s *Service) grant(t *testing.T, ctx context.Context, userID string) (operatorID string) {
	t.Helper()
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		operatorID, err = operatorauth.GrantTx(ctx, tx, userID, "admin")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.operator_accounts SET status='disabled' WHERE id=$1`, operatorID)
	})
	return operatorID
}

func TestTheLastAdminWhoCanSignInStays(t *testing.T) {
	s, ctx := testService(t)
	_, first := s.admin(t, ctx)
	other, second := s.admin(t, ctx)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, false)
	undo := errors.New("undo")
	disable := func(password, connected bool) (result error) {
		t.Helper()
		err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE operator_accounts SET status='disabled' WHERE id NOT IN ($1,$2)`, first, second); err != nil {
				return err
			}
			rules := signinrules.Default()
			rules.Password = password
			if err := signinrules.Store(ctx, tx, rules, "test"); err != nil {
				return err
			}
			if connected {
				if _, err := tx.Exec(ctx, `INSERT INTO user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$1,'')`, other, "oidc:"+p.ID); err != nil {
					return err
				}
			}
			_, result = operatorauth.SetDisabledTx(ctx, tx, "operator_test", first, true)
			return undo
		})
		if !errors.Is(err, undo) {
			t.Fatal(err)
		}
		return result
	}
	if err := disable(true, false); err != nil {
		t.Errorf("the other has a password: %v", err)
	}
	if err := disable(false, false); !errors.Is(err, operatorauth.ErrConflict) {
		t.Errorf("passwords are off and the other has no provider: %v", err)
	}
	if err := disable(false, true); err != nil {
		t.Errorf("the other has a provider: %v", err)
	}
}

func TestPasswordsGoOffOnlyForAnAdminWithAProvider(t *testing.T) {
	s, ctx := testService(t)
	mine, admin := s.admin(t, ctx)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, false)
	count := func() int {
		t.Helper()
		out, err := s.Settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return out.PasswordOnly
	}
	connect := func(userID string) {
		t.Helper()
		if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$1,'')`, userID, "oidc:"+p.ID); err != nil {
			t.Fatal(err)
		}
	}
	before := count()
	other, _ := s.account(t, ctx)
	if n := count(); n != before+1 {
		t.Fatalf("%d after %d: somebody with a password only", n, before)
	}
	connect(other)
	if n := count(); n != before {
		t.Fatalf("%d, not %d: they have a provider now", n, before)
	}
	off := signinrules.Default()
	off.Password = false
	if _, err := s.SaveRules(ctx, admin, off, false); err != ErrConnectFirst {
		t.Fatalf("another person's provider is not the admin's: %v", err)
	}
	connect(mine)
	if out, err := s.SaveRules(ctx, admin, off, false); err != nil || out.Rules.Password || out.PasswordOnly != before-1 {
		t.Fatalf("with a provider of their own: %+v %v", out, err)
	}
}

func TestAnAdminInvitesIntoATeam(t *testing.T) {
	s, ctx := testService(t)
	admin, operator := s.admin(t, ctx)
	team := "team-" + operator[len(operator)-12:]
	if _, err := s.Teams.Create(ctx, admin, teams.CreateRequest{TeamID: team, Name: "Team", OperationID: "create-" + team}); err != nil {
		t.Fatal(err)
	}
	out, err := s.Invite(ctx, operator, address("invited"), team, "member")
	if err != nil || out.URL == "" {
		t.Fatalf("%+v %v", out, err)
	}
	used, err := s.UseLink(ctx, LinkUse{Token: token(t, out.URL), Name: "Lisa", Password: testPassword})
	if err != nil || used.JoinedTeam == nil || used.JoinedTeam.ID != team {
		t.Fatalf("%+v %v", used, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND email_verified`, used.Session.UserID); n != 1 {
		t.Fatal("the server's admin named the address, so it counts as confirmed")
	}
}

func TestAnUnconfirmedAddressMakesAndTellsNothing(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})
	_, taken := s.account(t, ctx)
	for _, email := range []string{taken, address("free")} {
		for _, claims := range []map[string]any{{}, {"email_verified": false}} {
			claims["sub"], claims["email"] = "unconfirmed-"+email, email
			f.Claims = claims
			state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
			if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrEmailUnconfirmed || out.Session != nil {
				t.Fatalf("%s: %+v %v", email, out, err)
			}
		}
	}
	// The address from the userinfo answer is not confirmed by a word in the ID token.
	f.UserInfo = f.URL + "/userinfo"
	s.OIDC = &oidclogin.Client{HTTP: f.Client(), Key: testKey} // reads the issuer again
	f.Claims = map[string]any{"sub": "split", "email_verified": true}
	f.Info = map[string]any{"sub": "split", "email": taken}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrEmailUnconfirmed {
		t.Fatalf("two answers mixed: %v", err)
	}
}

func TestAProviderSwitchedOffMeanwhileSignsNobodyIn(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})
	email := address("late")
	f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	f.Asked = func() {
		if _, err := s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.sign_in_providers SET enabled=false WHERE id=$1`, p.ID); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrNotFound {
		t.Fatalf("%v", err)
	}
}

func TestASuspendedTeamInvitesNobody(t *testing.T) {
	s, ctx := testService(t)
	admin, operator := s.admin(t, ctx)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, false)
	team, email := "team-"+operator[len(operator)-12:], address("invited")
	if _, err := s.Teams.Create(ctx, admin, teams.CreateRequest{TeamID: team, OperationID: "create-" + team}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, operator, email, team, "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by='operator_test' WHERE team_id=$1`, team); err != nil {
		t.Fatal(err)
	}
	f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("%v", err)
	}
}

// Every admin needs an authenticator, in the admin panel and in the console, whichever way they prove who they are: without
// one the sign-in sets it up. An unknown address and a wrong password get the same answer.
func TestEveryAdminNeedsAnAuthenticator(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, email := s.account(t, ctx)
	if _, err := s.Operators.Login(ctx, email, testPassword); !errors.Is(err, operatorauth.ErrInvalid) {
		t.Fatalf("somebody who is no admin: %v", err)
	}
	s.grant(t, ctx, id)
	for _, wrong := range []string{email, address("nobody")} {
		if _, err := s.Operators.Login(ctx, wrong, "not the password"); !errors.Is(err, operatorauth.ErrInvalid) {
			t.Fatalf("%s with a wrong password: %v", wrong, err)
		}
	}
	f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeConnect, id)
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, id); err != nil {
		t.Fatal(err)
	}
	if out, err := s.PasswordSignIn(ctx, email, testPassword); err != nil || out.State != stepFactorSetup {
		t.Fatalf("an admin sets it up in the console too: %+v %v", out, err)
	}
	var session operatorauth.Session
	both := func(want operatorauth.MFAState, state string) {
		t.Helper()
		var err error
		if session, err = s.Operators.Login(ctx, email, testPassword); err != nil || session.MFA != want {
			t.Fatalf("the password: %q %v, want %q", session.MFA, err, want)
		}
		back, browser := s.trip(t, ctx, f, p.ID, PurposeAdminPanel, "")
		out, err := s.FinishProvider(ctx, p.ID, "code", back, browser, "")
		if err != nil || out.Operator == nil || out.State != state || out.Operator.MFA != want {
			t.Fatalf("the provider: %+v %v, want %q", out, err, state)
		}
		for name, token := range map[string]string{"password": session.Token, "provider": out.Operator.Token} {
			if _, err := s.Operators.Authenticate(ctx, token, "", false); !errors.Is(err, operatorauth.ErrInvalid) {
				t.Fatalf("the %s alone opens the panel: %v", name, err)
			}
		}
	}
	both(operatorauth.MFAEnroll, stepFactorSetup)
	enrollment, err := s.Operators.EnrollStart(ctx, session.Token, session.CSRF)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := credentials.TOTPCode(enrollment.Secret, time.Now())
	if _, _, err = s.Operators.EnrollConfirm(ctx, session.Token, session.CSRF, code); err != nil {
		t.Fatal(err)
	}
	both(operatorauth.MFAVerify, stepFactor)
}

func TestAddProviderAcceptsPreallocatedID(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	s.OIDC.HTTP = f.Client()
	list, err := s.Providers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := list.Next
	if !validProviderID(next.ID) || next.CallbackURL != console+"/login/provider/"+next.ID || next.AdminCallbackURL != panel+"/login/provider/"+next.ID {
		t.Fatalf("unexpected next provider: %+v", next)
	}
	secret := "client secret"
	base := ProviderInput{Name: "Company", Issuer: f.URL, ClientID: "client", ClientSecret: &secret, On: true}
	for _, bad := range []string{"short", "ABCDEF0123456789", "0123456789abcdeg", " 0123456789abcde", "0123456789abcdef0"} {
		in := base
		in.ID = bad
		if _, err := s.AddProvider(ctx, "operator_test", in); !errors.Is(err, ErrInvalid) {
			t.Errorf("malformed ID %q: got %v, want ErrInvalid", bad, err)
		}
	}
	in := base
	in.ID = next.ID
	added, err := s.AddProvider(ctx, "operator_test", in)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.RemoveProvider(context.Background(), "operator_test", added.ID) })
	if added.ID != next.ID || added.CallbackURL != next.CallbackURL || added.AdminCallbackURL != next.AdminCallbackURL {
		t.Fatalf("added %+v, want %+v", added, next)
	}
	if _, err := s.AddProvider(ctx, "operator_test", in); !errors.Is(err, ErrProviderIDTaken) {
		t.Fatalf("taken ID: got %v, want ErrProviderIDTaken", err)
	}
	generated, err := s.AddProvider(ctx, "operator_test", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.RemoveProvider(context.Background(), "operator_test", generated.ID) })
	if !validProviderID(generated.ID) || generated.ID == next.ID {
		t.Fatalf("generated ID %q invalid or reused", generated.ID)
	}
}
