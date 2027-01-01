package signin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

const (
	testKey      = "test-encryption-key-for-own-accounts"
	testPassword = "a long enough test password"
	console      = "https://console.example.test"
	panel        = "https://admin.example.test"
	api          = "https://api.example.test"
)

func testService(t *testing.T) (*Service, context.Context) {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Pool().Exec(context.Background(), `INSERT INTO paperboat.operator_accounts(id,email,password_hash,role,status) VALUES('operator_test','operator_test@test.invalid','unused test login','admin','disabled') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	limits := config.Default().Billing.Limits // a server with its own accounts sells nothing
	limits.NoPlans = true
	planlimits.Configure(limits, "")
	keys := []string{"test-session-key-for-own-accounts"}
	authService := auth.NewService(store, nil, nil, keys, true, console)
	authService.UseOwnAccounts()
	devices := auth.NewDeviceService(store, audit.NewWriter(store), config.Default().CLIAuth, keys)
	devices.UseOwnAccounts()
	devices.ConfigureAuthorizationEncryptionKey(testKey)
	teamService := teams.NewService(store)
	teamService.UseLinks()
	s := &Service{Store: store, Auth: authService, Devices: devices, Operators: &operatorauth.Service{Store: store, SecretKey: testKey, OwnAccounts: true},
		Accounts: accountdeletion.New(store, usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil), config.Default().Mail),
		Teams:    teamService, Key: testKey, ConsoleOrigin: console, AdminOrigin: panel, PublicBaseURL: api, OIDC: &oidclogin.Client{HTTP: ProviderClient(), Key: testKey}}
	s.Operators.Changed, s.Operators.Notice = s.OperatorChangedTx, s.AdminPanelNoticeTx
	if s.Passkeys, err = passkeys.Console(console); err != nil {
		t.Fatal(err)
	}
	if s.Operators.Passkeys, err = passkeys.Admin(panel); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_settings WHERE name='sign_in'`)
	})
	return s, audit.WithClient(context.Background(), audit.Client{IP: "203.0.113.7", UserAgent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0"})
}

func (s *Service) set(t *testing.T, change func(*signinrules.Rules)) {
	t.Helper()
	r := signinrules.Default()
	change(&r)
	r, err := r.Clean()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error { return signinrules.Store(ctx, tx, r, "test") }); err != nil {
		t.Fatal(err)
	}
}

func address(name string) string { return name + "-" + uuid.NewString()[:8] + "@example.test" }

// account makes a person with a password whose address nobody confirmed, as a team's own invitation without mail does.
func (s *Service) account(t *testing.T, ctx context.Context) (id, email string) {
	t.Helper()
	email = address("person")
	out, err := s.Invite(ctx, "operator_test", email, "", "")
	if err != nil || out.URL == "" || out.Mailed {
		t.Fatalf("invite: %+v %v", out, err)
	}
	used, err := s.UseLink(ctx, LinkUse{Token: token(t, out.URL), Name: "Lisa", Password: testPassword})
	if err != nil || used.State != StateSignedIn {
		t.Fatalf("use the invitation: %+v %v", used, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND email_verified`, used.Session.UserID); n != 1 {
		t.Fatal("an invitation of the server's admin confirms the address, without mail too")
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET email_verified=false WHERE id=$1`, used.Session.UserID); err != nil {
		t.Fatal(err)
	}
	return used.Session.UserID, email
}

func token(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Path != "/link" || u.RawQuery != "" || !strings.HasPrefix(u.Fragment, "token=") {
		t.Fatalf("a link carries its secret behind #: %q", link)
	}
	return strings.TrimPrefix(u.Fragment, "token=")
}

// enroll turns the second factor on and returns a clock-free way to make its codes.
func (s *Service) enroll(t *testing.T, ctx context.Context, p Person) (secret string, recovery []string, out Outcome) {
	t.Helper()
	setup, err := s.SetupFactor(ctx, p, Proof{Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	// A code is good once: the step before now confirms, so the present one is left for the sign-in after it.
	code, _ := credentials.TOTPCode(setup.Secret, time.Now().Add(-credentials.TOTPPeriod*time.Second))
	recovery, out, err = s.ConfirmFactor(ctx, p, code)
	if err != nil || len(recovery) != credentials.RecoveryCodeCount {
		t.Fatalf("confirm: %d codes, %v", len(recovery), err)
	}
	return setup.Secret, recovery, out
}

func TestAWrongPasswordAnUnknownAddressAndALockedNetworkGetOneAnswer(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	if _, err := s.PasswordSignIn(ctx, address("nobody"), testPassword); err != ErrWrongCredentials {
		t.Fatalf("unknown address: %v", err)
	}
	for i := range credentials.MaxFailures {
		if _, err := s.PasswordSignIn(ctx, email, "not the password"); err != ErrWrongCredentials {
			t.Fatalf("wrong password %d: %v", i, err)
		}
	}
	if _, err := s.PasswordSignIn(ctx, email, testPassword); err != ErrWrongCredentials {
		t.Fatalf("a locked network must get the answer to a wrong password: %v", err)
	}
	// Whoever knows only the address keeps nobody out: the owner signs in from another network, and that frees no other one.
	elsewhere := audit.WithClient(ctx, audit.Client{IP: "198.51.100.9"})
	if out, err := s.PasswordSignIn(elsewhere, email, testPassword); err != nil || out.State != StateSignedIn {
		t.Fatalf("the owner on another network: %+v %v", out, err)
	}
	if _, err := s.PasswordSignIn(ctx, email, testPassword); err != ErrWrongCredentials {
		t.Fatalf("the stranger's network after the owner signed in: %v", err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.auth_rate_limits SET window_start=now()-interval '1 second' WHERE bucket_key LIKE 'wrong-password:user_credentials:'||$1||':from:%'`, id); err != nil {
		t.Fatal(err)
	}
	out, err := s.PasswordSignIn(ctx, strings.ToUpper(email), testPassword)
	if err != nil || out.State != StateSignedIn {
		t.Fatalf("after the lock: %+v %v", out, err)
	}
	var client, from string
	var days float64
	if err = s.Store.Pool().QueryRow(ctx, `SELECT client,address,extract(epoch FROM expires_at-created_at)/86400 FROM paperboat.sessions WHERE id=$1`, out.Session.ID).Scan(&client, &from, &days); err != nil {
		t.Fatal(err)
	}
	if client != "Firefox on Linux" || from != "203.0.113.7" || days < 29.9 || days > 30.1 {
		t.Fatalf("session: %q %q %v days", client, from, days)
	}
}

// A hundred wrong passwords in an hour, from however many networks, lock the account itself.
func TestGuessesFromManyNetworksLockTheAccount(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	from := func(n int) context.Context {
		return audit.WithClient(ctx, audit.Client{IP: fmt.Sprintf("2001:db8:0:%x::1", n)})
	}
	if _, err := s.PasswordSignIn(from(1), email, "not the password"); err != ErrWrongCredentials {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.auth_rate_limits SET request_count=98 WHERE bucket_key='wrong-password:user_credentials:'||$1||':all'`, id); err != nil {
		t.Fatal(err)
	}
	for n, last := range []bool{false, true} {
		if _, err := s.PasswordSignIn(from(10+n), email, "not the password"); err != ErrWrongCredentials {
			t.Fatal(err)
		}
		out, err := s.PasswordSignIn(from(20+n), email, testPassword)
		if last && err != ErrWrongCredentials || !last && (err != nil || out.State != StateSignedIn) {
			t.Fatalf("after %d wrong passwords: %+v %v", 99+n, out, err)
		}
	}
	// A new password through a link ends that lock.
	reset, err := s.ResetLink(ctx, "operator_test", "admin", id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: token(t, reset.URL), Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if out, err := s.PasswordSignIn(from(10), email, testPassword); err != nil || out.State != StateSignedIn {
		t.Fatalf("after a new password: %+v %v", out, err)
	}
	// A signed-in person's wrong password counts for the account, wherever they are.
	other, email := s.account(t, ctx)
	for n := range credentials.MaxFailures {
		if err := s.ChangePassword(from(30+n), other, "", Proof{Password: "not the password"}, testPassword+" 2"); err != ErrWrongCredentials {
			t.Fatal(err)
		}
	}
	if _, err := s.PasswordSignIn(from(40), email, testPassword); err != ErrWrongCredentials {
		t.Fatalf("after five wrong present passwords: %v", err)
	}
}

// A mailed link proves the address, so wrong passwords count no more. Wrong codes do: a mailbox alone must not go on guessing them.
func TestAMailedNewPasswordEndsTheLockOfPasswordsAndNotOfCodes(t *testing.T) {
	s, ctx := testService(t)
	elsewhere := audit.WithClient(ctx, audit.Client{IP: "198.51.100.9"})
	id, email := s.account(t, ctx)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET email_verified=true WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	secret, _, _ := s.enroll(t, ctx, Person{UserID: id})
	for range credentials.MaxFailures {
		_, _ = s.PasswordSignIn(ctx, email, "not the password")
	}
	waits, err := s.PasswordSignIn(elsewhere, email, testPassword)
	if err != nil || waits.State != stepFactor {
		t.Fatalf("%+v %v", waits, err)
	}
	for range credentials.MaxFailures {
		_, _ = s.VerifyFactor(elsewhere, waits.Session.Token, waits.Session.CSRFToken, "000000")
	}
	var link string
	if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Reset, Email: email, UserID: id, Mailed: true, CreatedBy: "forgot", ExpiresAt: time.Now().Add(time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: link, Password: testPassword})
	if err != nil || out.State != stepFactor {
		t.Fatalf("%+v %v", out, err)
	}
	code, _ := credentials.TOTPCode(secret, time.Now())
	if _, err = s.VerifyFactor(ctx, out.Session.Token, out.Session.CSRFToken, code); !errors.Is(err, credentials.ErrLocked) {
		t.Fatalf("the lock of the wrong codes: %v", err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_credentials SET locked_until=now()-interval '1 second' WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if out, err = s.PasswordSignIn(ctx, email, testPassword); err != nil || out.State != stepFactor {
		t.Fatalf("the network of the wrong passwords: %+v %v", out, err)
	}
}

func TestAnUnfinishedSignInIsNoSession(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	secret, recovery, _ := s.enroll(t, ctx, Person{UserID: id})
	out, err := s.PasswordSignIn(ctx, email, testPassword)
	if err != nil || out.State != stepFactor {
		t.Fatalf("password: %+v %v", out, err)
	}
	var sessions int
	if err = s.Store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL`, id).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("sessions before the second factor (turning it on ended the others): %d %v", sessions, err)
	}
	if _, err = s.VerifyFactor(ctx, out.Session.Token, "another page's", "000000"); !errors.Is(err, auth.ErrCSRF) {
		t.Fatalf("without the CSRF token: %v", err)
	}
	if _, err = s.VerifyFactor(ctx, out.Session.Token, out.Session.CSRFToken, "000000"); err != ErrWrongCode {
		t.Fatalf("wrong code: %v", err)
	}
	code, _ := credentials.TOTPCode(secret, time.Now())
	done, err := s.VerifyFactor(ctx, out.Session.Token, out.Session.CSRFToken, code)
	if err != nil || done.State != StateSignedIn || done.Session.Token == out.Session.Token {
		t.Fatalf("the right code makes a new session with a new cookie: %+v %v", done, err)
	}
	if _, err = s.VerifyFactor(ctx, out.Session.Token, out.Session.CSRFToken, code); err != ErrExpired {
		t.Fatalf("the unfinished sign-in is used up: %v", err)
	}
	// The same code again, in another sign-in: refused, and each recovery code works once.
	again, _ := s.PasswordSignIn(ctx, email, testPassword)
	if _, err = s.VerifyFactor(ctx, again.Session.Token, again.Session.CSRFToken, code); err != ErrWrongCode {
		t.Fatalf("replayed code: %v", err)
	}
	if _, err = s.VerifyFactor(ctx, again.Session.Token, again.Session.CSRFToken, recovery[0]); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	again, _ = s.PasswordSignIn(ctx, email, testPassword)
	if _, err = s.VerifyFactor(ctx, again.Session.Token, again.Session.CSRFToken, recovery[0]); err != ErrWrongCode {
		t.Fatalf("used recovery code: %v", err)
	}
	// Five wrong codes in a row lock the account and end the sign-in, so guessing on needs the password again.
	for range credentials.MaxFailures {
		_, err = s.VerifyFactor(ctx, again.Session.Token, again.Session.CSRFToken, "000000")
	}
	if !errors.Is(err, ErrExpired) {
		t.Fatalf("after the lock: %v", err)
	}
}

// The admin's word confirms the address of somebody who signed up on a server without mail; they stay signed in.
func TestAnAdminConfirmsAnAddress(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	if err := s.ConfirmAddress(ctx, "operator_test", id); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users u JOIN paperboat.sessions s ON s.user_id=u.id AND s.revoked_at IS NULL WHERE u.id=$1 AND u.email_verified`, id); n == 0 {
		t.Fatal("the address is not confirmed, or the person was signed out")
	}
	if err := s.ConfirmAddress(ctx, "operator_test", "user_nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nobody's address: %v", err)
	}
}

func TestAResetLinkWorksOnceAndEndsEverySignIn(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	s.enroll(t, ctx, Person{UserID: id})
	first, err := s.ResetLink(ctx, "operator_test", "support", id)
	if err != nil || first.URL == "" {
		t.Fatalf("%+v %v", first, err)
	}
	second, err := s.ResetLink(ctx, "operator_test", "support", id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.InspectLink(ctx, token(t, first.URL), ""); !errors.Is(err, signinlinks.ErrInvalid) {
		t.Fatalf("a newer link replaces the older: %v", err)
	}
	for range 3 { // looking never uses it up
		info, err := s.InspectLink(ctx, token(t, second.URL), "")
		if err != nil || info.Kind != signinlinks.Reset || !info.NeedsPassword || info.NeedsName || info.Email != email {
			t.Fatalf("%+v %v", info, err)
		}
	}
	const next = "another long test password"
	if _, err = s.UseLink(ctx, LinkUse{Token: token(t, second.URL), Password: "short"}); !errors.Is(err, credentials.ErrPasswordLength) {
		t.Fatalf("short password: %v", err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: token(t, second.URL), Password: next})
	if err != nil || out.State != stepFactor {
		t.Fatalf("the second factor is still asked for: %+v %v", out, err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: token(t, second.URL), Password: next}); !errors.Is(err, signinlinks.ErrInvalid) {
		t.Fatalf("second use: %v", err)
	}
	var live int
	if err = s.Store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL`, id).Scan(&live); err != nil || live != 0 {
		t.Fatalf("live sessions: %d %v", live, err)
	}
	if _, err = s.PasswordSignIn(ctx, email, testPassword); err != ErrWrongCredentials {
		t.Fatalf("old password: %v", err)
	}
	var expired string
	if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		expired, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Reset, Email: email, UserID: id, CreatedBy: "test", ExpiresAt: time.Now().Add(-time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: expired, Password: next}); !errors.Is(err, signinlinks.ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
}

func TestRegistrationFollowsTheRules(t *testing.T) {
	s, ctx := testService(t)
	if _, _, err := s.SignUp(ctx, address("new"), "New", testPassword); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("off: %v", err)
	}
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.RegistrationList = signinrules.RegistrationsList, []string{"*@example.test"}
	})
	if _, _, err := s.SignUp(ctx, address("new"), "New", testPassword); !errors.Is(err, auth.ErrNotOnList) {
		t.Fatalf("a domain needs a proven address, and without mail nothing proves it: %v", err)
	}
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.RegistrationList, r.AutomaticApproval = signinrules.RegistrationsList, []string{"203.0.113.0/24"}, true
	})
	email := address("office")
	out, _, err := s.SignUp(ctx, email, "New", testPassword)
	if err != nil || out.State != StateSignedIn {
		t.Fatalf("by the range: %+v %v", out, err)
	}
	var verified bool
	if err = s.Store.Pool().QueryRow(ctx, `SELECT email_verified FROM paperboat.users WHERE id=$1`, out.Session.UserID).Scan(&verified); err != nil || verified {
		t.Fatalf("nobody proved the address: %v %v", verified, err)
	}
	local, domain, _ := strings.Cut(email, "@")
	if _, _, err = s.SignUp(ctx, local+"+two@"+domain, "New", testPassword); !errors.Is(err, auth.ErrAccountExists) {
		t.Fatalf("one account per address, in any spelling: %v", err)
	}
	elsewhere := audit.WithClient(ctx, audit.Client{IP: "198.51.100.9"})
	if _, _, err = s.SignUp(elsewhere, address("new"), "New", testPassword); !errors.Is(err, auth.ErrNotOnList) {
		t.Fatalf("from elsewhere: %v", err)
	}
}

func TestSignUpWithMailSaysTheSameForAnAddressThatHasAnAccount(t *testing.T) {
	s, ctx := testService(t)
	_, taken := s.account(t, ctx)
	s.Mail = config.Default().Mail
	t.Cleanup(mailtest.On(t, s.Store))
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})
	fresh := address("fresh")
	for _, email := range []string{taken, fresh} {
		out, browser, err := s.SignUp(ctx, email, "New", testPassword)
		if err != nil || out.State != StateConfirmEmail || out.Session != nil || browser == "" {
			t.Fatalf("%+v %q %v", out, browser, err)
		}
	}
	var accounts int
	if err := s.Store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.users WHERE primary_email=$1`, fresh).Scan(&accounts); err != nil || accounts != 0 {
		t.Fatalf("the account comes with the confirmed address: %d %v", accounts, err)
	}
	// Another spelling may be another person's mailbox: the notice goes to the address of the account.
	local, domain, _ := strings.Cut(taken, "@")
	other := local + "+other@" + domain
	if _, _, err := s.SignUp(ctx, other, "New", testPassword); err != nil {
		t.Fatal(err)
	}
	var toAccount, toOther int
	if err := s.Store.Pool().QueryRow(ctx, `SELECT count(*) FILTER (WHERE payload::text LIKE '%'||$1||'%'),count(*) FILTER (WHERE payload::text LIKE '%'||$2||'%') FROM paperboat.transactional_mail_outbox`, taken, other).Scan(&toAccount, &toOther); err != nil || toAccount != 2 || toOther != 0 {
		t.Fatalf("mails to the account %d, to the other spelling %d: %v", toAccount, toOther, err)
	}
	// Whoever holds the link but did not choose the password (somebody else signed up with this address) gets nothing.
	var link string
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		hash, err := credentials.HashPassword(context.Background(), testPassword)
		if err != nil {
			return err
		}
		link, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.ConfirmEmail, Email: fresh, Mailed: true, CreatedBy: "registration", ExpiresAt: time.Now().Add(time.Hour), Name: "New", PasswordHash: hash, Browser: credentials.Hash("cookie")})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if info, err := s.InspectLink(ctx, link, "another cookie"); err != nil || !info.NeedsPassword {
		t.Fatalf("%+v %v", info, err)
	}
	if _, err := s.UseLink(ctx, LinkUse{Token: link, Password: "not the password"}); err != ErrWrongCredentials {
		t.Fatalf("wrong password: %v", err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: link, Browser: "cookie"})
	if err != nil || out.State != StateSignedIn {
		t.Fatalf("the browser that signed up: %+v %v", out, err)
	}
}

func TestTheAddressRuleHoldsAtSignIn(t *testing.T) {
	s, ctx := testService(t)
	_, email := s.account(t, ctx)
	s.set(t, func(r *signinrules.Rules) { r.SignInRanges = []string{"198.51.100.0/24"} })
	if _, err := s.PasswordSignIn(ctx, email, testPassword); !errors.Is(err, signinrules.ErrAddress) {
		t.Fatalf("from outside: %v", err)
	}
	inside := audit.WithClient(ctx, audit.Client{IP: "198.51.100.3"})
	if out, err := s.PasswordSignIn(inside, email, testPassword); err != nil || out.State != StateSignedIn {
		t.Fatalf("from inside: %+v %v", out, err)
	}
	rules := signinrules.Default()
	rules.AdminRanges = []string{"198.51.100.0/24"}
	if _, err := s.SaveRules(ctx, "operator_test", rules, false); err != ErrLocksYouOut {
		t.Fatalf("a rule without the address it is saved from: %v", err)
	}
	rules = signinrules.Default()
	rules.Registrations, rules.JoinTeamID = signinrules.RegistrationsEveryone, "team"
	if _, err := s.SaveRules(ctx, "operator_test", rules, false); err != ErrEveryoneJoins {
		t.Fatalf("everyone and a team: %v", err)
	}
}

func TestAFirstPasswordNeedsTheSecondFactor(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	secret, _, _ := s.enroll(t, ctx, Person{UserID: id})
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_credentials SET password_hash=NULL WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, id, "", Proof{}, testPassword); err != ErrWrongCode {
		t.Fatalf("without a code: %v", err)
	}
	code, _ := credentials.TOTPCode(secret, time.Now())
	if err := s.ChangePassword(ctx, id, "", Proof{Code: code}, testPassword); err != nil {
		t.Fatal(err)
	}
	if out, err := s.PasswordSignIn(ctx, email, testPassword); err != nil || out.State != stepFactor {
		t.Fatalf("%+v %v", out, err)
	}
}

// Making the stored hash stronger is no proof of the second factor, so wrong codes stay counted.
func TestAStrongerHashKeepsTheCountOfWrongTries(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_credentials SET failed_attempts=3 WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	var failed int
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var stored string
		if err := tx.QueryRow(ctx, `SELECT password_hash FROM user_credentials WHERE user_id=$1`, id).Scan(&stored); err != nil {
			return err
		}
		if ok, err := credentials.People.ChangePassword(ctx, tx, id, stored, stored+"x"); err != nil || !ok {
			t.Errorf("%v %v", ok, err)
		}
		return tx.QueryRow(ctx, `SELECT failed_attempts FROM user_credentials WHERE user_id=$1`, id).Scan(&failed)
	}); err != nil || failed != 3 {
		t.Fatalf("%d %v", failed, err)
	}
}

func TestAPasswordChangeNeedsTheAuthenticator(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	secret, recovery, _ := s.enroll(t, ctx, Person{UserID: id})
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_totp SET next_secret_cipher=secret_cipher,next_expires_at=now()+interval '10 minutes' WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	s.agent(t, ctx, id)
	const next = "another long test password"
	for _, code := range []string{"", recovery[0]} {
		if err := s.ChangePassword(ctx, id, "", Proof{Password: testPassword, Code: code}, next); err != ErrWrongCode {
			t.Fatalf("with %q: %v", code, err)
		}
	}
	code, _ := credentials.TOTPCode(secret, time.Now())
	if err := s.ChangePassword(ctx, id, "", Proof{Password: "not the password", Code: code}, next); err != ErrWrongCredentials {
		t.Fatalf("wrong password: %v", err)
	}
	if err := s.ChangePassword(ctx, id, "", Proof{Password: testPassword, Code: code}, next); err != nil {
		t.Fatalf("a wrong password leaves the code unspent: %v", err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.user_totp WHERE user_id=$1 AND next_secret_cipher IS NOT NULL`, id); n != 0 {
		t.Fatal("an authenticator begun with the old password still counts")
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.agent_tokens WHERE user_id=$1`, id); n != 1 {
		t.Fatal("an ordinary change ended an agent")
	}
	if _, err := s.PasswordSignIn(ctx, email, next); err != nil {
		t.Fatal(err)
	}
	link, err := s.ResetLink(ctx, "operator_test", "admin", id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: token(t, link.URL), Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.agent_tokens WHERE user_id=$1`, id); n != 0 {
		t.Fatal("a password reset left an agent")
	}
}

// agent gives the person an AI agent with one token.
func (s *Service) agent(t *testing.T, ctx context.Context, userID string) {
	t.Helper()
	if _, err := s.Store.Pool().Exec(ctx, `WITH c AS (INSERT INTO paperboat.agent_clients(client_id,name,redirect_uris) VALUES($1,'An agent','{http://127.0.0.1/cb}') RETURNING client_id)
 INSERT INTO paperboat.agent_tokens(token_hash,kind,consent_id,user_id,client_id,expires_at) SELECT $2,'refresh',$1,$3,client_id,now()+interval '1 day' FROM c`, uuid.NewString(), credentials.Hash(credentials.Token()), userID); err != nil {
		t.Fatal(err)
	}
}

func (s *Service) count(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	if err := s.Store.Pool().QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Somebody made an account with another person's address and secured it for themselves. The mail to the address gives it to
// the person, and nothing of the other's opens it any more.
func TestTheFirstConfirmedAddressEndsEverythingFromBefore(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, email := s.account(t, ctx)
	s.enroll(t, ctx, Person{UserID: id})
	s.agent(t, ctx, id)
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$1,'')`, id, "oidc:"+p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,expires_at) VALUES($1,$2,'ci',$3,now()+interval '1 day')`, "tok_"+uuid.NewString(), id, credentials.Hash(id)); err != nil {
		t.Fatal(err)
	}
	// A computer they joined, with its login, a session into it and its certificate.
	for _, query := range []string{
		`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state,desired_version,applied_state,applied_version,created_at,updated_at) VALUES($1||'_env',$1||'_env',$1,'active',1,'ready',1,now(),now())`,
		`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1||'_m',$1,$1||'_env','m','linux','amd64','/w','online','occupied',true,1)`,
		`INSERT INTO paperboat.cli_client_sessions(id,user_id,user_machine_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1||'_cli',$1,$1||'_m','pb','computer','cli','linux','{}','active',now(),now())`,
		`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,capabilities,operation_id) VALUES('control_plane_signed',$1||'_access',$1||'_m',$1,$1||'_env',$1||'_cli','https://machine.example.test','jti_'||$1,now()+interval '1 hour',ARRAY['terminal'],'op_'||$1)`,
		`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key) VALUES(sha256(convert_to('q'||$1,'UTF8')),$1,$1||'_m','machine',1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||$1,'UTF8')),now(),now()+interval '1 day','key',sha256(convert_to('s'||$1,'UTF8')))`,
	} {
		if _, err := s.Store.Pool().Exec(ctx, query, id); err != nil {
			t.Fatal(err)
		}
	}
	var link string
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Reset, Email: email, UserID: id, Mailed: true, CreatedBy: "forgot", ExpiresAt: time.Now().Add(time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: link, Password: "another long test password"})
	if err != nil || out.State != StateSignedIn {
		t.Fatalf("no second factor of somebody else is asked for: %+v %v", out, err)
	}
	if n := s.count(t, `SELECT (SELECT count(*) FROM paperboat.user_identities WHERE user_id=$1)+(SELECT count(*) FROM paperboat.user_totp WHERE user_id=$1)+(SELECT count(*) FROM paperboat.user_recovery_codes WHERE user_id=$1)
 +(SELECT count(*) FROM paperboat.agent_tokens WHERE user_id=$1)+(SELECT count(*) FROM paperboat.api_tokens WHERE account_id=$1 AND revoked_at IS NULL)
 +(SELECT count(*) FROM paperboat.cli_client_sessions WHERE user_id=$1 AND state='active')+(SELECT count(*) FROM paperboat.user_machine_access_sessions WHERE user_id=$1 AND state='active')
 +(SELECT count(*) FROM paperboat.peer_endpoint_certificates WHERE user_id=$1 AND revoked_at IS NULL)`, id); n != 0 {
		t.Fatalf("%d ways in from before are left", n)
	}
}

// An admin whose address was never confirmed keeps the authenticator: a mail to the address alone does not open the admin panel.
func TestAMailedLinkKeepsAnAdminsAuthenticator(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	s.enroll(t, ctx, Person{UserID: id})
	s.grant(t, ctx, id)
	var link string
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Reset, Email: email, UserID: id, Mailed: true, CreatedBy: "forgot", ExpiresAt: time.Now().Add(time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := s.UseLink(ctx, LinkUse{Token: link, Password: "another long test password"}); err != nil || out.State != stepFactor {
		t.Fatalf("the authenticator is not asked for: %+v %v", out, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.user_totp WHERE user_id=$1`, id); n != 1 {
		t.Fatalf("%d authenticators, want the admin's own", n)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND email_verified`, id); n != 1 {
		t.Fatal("the link did not confirm the address")
	}
}

// The first admin's address may have an account that somebody else made: they take it over without its second factor and logins.
func TestTheFirstAdminTakesOverAnUnconfirmedAccount(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	s.enroll(t, ctx, Person{UserID: id})
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.user_identities(user_id,provider,provider_subject,email) VALUES($1,'oidc:test',$1,'')`, id); err != nil {
		t.Fatal(err)
	}
	undo := errors.New("undo") // the other admins of the test database stay
	err := s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operator_accounts SET status='disabled' WHERE status='active'`); err != nil {
			return err
		}
		hash, err := credentials.HashPassword(ctx, "the first admin's own password")
		if err != nil {
			return err
		}
		out, err := s.useFirstAdminTx(ctx, tx, linkUse{LinkInfo: LinkInfo{Email: email, userID: id}, hash: hash})
		if err != nil || out.State != stepFactorSetup || out.Operator == nil {
			t.Errorf("no second factor of somebody else is asked for: %+v %v", out, err)
		}
		if err != nil {
			return err
		}
		var left int
		var confirmed bool
		if err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM user_identities WHERE user_id=$1)+(SELECT count(*) FROM user_totp WHERE user_id=$1),email_verified FROM users WHERE id=$1`, id).Scan(&left, &confirmed); err != nil || left != 0 || !confirmed {
			t.Errorf("left %d confirmed %t: %v", left, confirmed, err)
		}
		return undo
	})
	if !errors.Is(err, undo) {
		t.Fatal(err)
	}
}

// An account with one form of an address stands in the way of a sign-up with another, so both forms find it.
func TestAForgottenPasswordFindsEveryFormOfTheAddress(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	tagged := strings.Replace(email, "@", "+tag@", 1)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET primary_email=$2 WHERE id=$1`, id, tagged); err != nil {
		t.Fatal(err)
	}
	s.Mail = config.Default().Mail
	t.Cleanup(mailtest.On(t, s.Store))
	if err := s.Forgot(ctx, email); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.sign_in_links WHERE user_id=$1 AND kind='reset' AND email=$2`, id, tagged); n != 1 {
		t.Fatalf("%d links to the account's own address", n)
	}
}

func TestSigningOutElsewhereEndsOpenLinksAndTrips(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, _ := s.account(t, ctx)
	link, err := s.ResetLink(ctx, "operator_test", "admin", id)
	if err != nil {
		t.Fatal(err)
	}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeConnect, id)
	if err = s.EndOtherSignIns(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Store.Pool().Query(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(metadata->>'count','')
 FROM paperboat.audit_events WHERE event_type='user.signed_out_elsewhere' AND resource_id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	signedOutCount := 0
	for rows.Next() {
		var actorType, actorID, result, resourceType, rawCount string
		if err = rows.Scan(&actorType, &actorID, &result, &resourceType, &rawCount); err != nil {
			t.Fatal(err)
		}
		var n int64
		if err = json.Unmarshal([]byte(rawCount), &n); err != nil {
			t.Fatal(err)
		}
		if actorType != "user" || actorID != id || result != "success" || resourceType != "user" || n != 1 {
			t.Fatalf("user.signed_out_elsewhere = actor_type=%q actor_user_id=%q result=%q resource_type=%q count=%d", actorType, actorID, result, resourceType, n)
		}
		signedOutCount++
	}
	if rows.Err() != nil || signedOutCount != 1 {
		t.Fatalf("user.signed_out_elsewhere count = %d, want 1 (%v)", signedOutCount, rows.Err())
	}
	if _, err = s.InspectLink(ctx, token(t, link.URL), ""); !errors.Is(err, signinlinks.ErrInvalid) {
		t.Fatalf("an open link: %v", err)
	}
	if _, err = s.FinishProvider(ctx, p.ID, "code", state, browser, id); err != ErrExpired {
		t.Fatalf("a trip to a provider: %v", err)
	}
}

func TestSignUpDoesNotUseUpTheMailsForAForgottenPassword(t *testing.T) {
	s, ctx := testService(t)
	email := address("mails")
	may := func(form string) (ok bool) {
		t.Helper()
		if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			ok, err = mayMailTx(ctx, tx, form, email)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for range mailsPerHour {
		may("sign-up")
	}
	if may("sign-up") || !may("forgot") {
		t.Fatal("each form has its own count")
	}
}

func TestAStrangerDoesNotUseUpTheMailsOfAnAddress(t *testing.T) {
	s, ctx := testService(t)
	email := address("mails-network")
	// asks sends the form n times from one network and answers how many mails it got.
	asks := func(ip string, n int) (mails int) {
		t.Helper()
		from := audit.WithClient(ctx, audit.Client{IP: ip})
		for range n {
			if err := s.Store.InTx(from, func(ctx context.Context, tx *db.Tx) error {
				may, err := mayMailTx(ctx, tx, "forgot", email)
				if may {
					mails++
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		return mails
	}
	if got := asks("198.51.100.9", 3*mailsPerHourInAll); got != mailsPerHour {
		t.Fatalf("one network got %d mails, want %d", got, mailsPerHour)
	}
	if asks("203.0.113.7", 1) != 1 {
		t.Fatal("a stranger's network used up the owner's mails")
	}
	got := mailsPerHour + 1
	for n := range mailsPerHourInAll {
		got += asks(fmt.Sprintf("192.0.2.%d", n+1), 2)
	}
	if got != mailsPerHourInAll {
		t.Fatalf("all networks together got %d mails, want %d", got, mailsPerHourInAll)
	}
}

// whileMailIsRemoved runs act while another transaction takes the mail server away, and ends that one once act waits for it.
func (s *Service) whileMailIsRemoved(t *testing.T, ctx context.Context, act func() error) {
	t.Helper()
	t.Cleanup(mailtest.On(t, s.Store))
	tx, err := s.Store.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = tx.Exec(ctx, `DELETE FROM paperboat.installation_settings WHERE name='mail_server'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- act() }()
	for deadline := time.Now().Add(20 * time.Second); s.count(t, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("nothing waited for the removal")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

// An invitation or a sign-up that meets the removal of the mail server ends as without mail: no mail stays behind, and nobody
// waits for one.
func TestTheMailServerIsRemovedDuringAnInvitationAndASignUp(t *testing.T) {
	s, ctx := testService(t)
	s.Mail = config.Default().Mail
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})
	invited, fresh := address("invited"), address("fresh")
	s.whileMailIsRemoved(t, ctx, func() error {
		out, err := s.Invite(ctx, "operator_test", invited, "", "")
		if err == nil && (out.Mailed || out.URL == "") {
			err = fmt.Errorf("invitation: %+v", out)
		}
		return err
	})
	s.whileMailIsRemoved(t, ctx, func() error {
		out, _, err := s.SignUp(ctx, fresh, "New", testPassword)
		if err == nil && out.State != StateSignedIn {
			err = fmt.Errorf("sign-up: %+v", out)
		}
		return err
	})
	if n := s.count(t, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload::text LIKE '%'||$1||'%' OR payload::text LIKE '%'||$2||'%'`, invited, fresh); n != 0 {
		t.Fatalf("%d mails stayed behind", n)
	}
}

func TestOnlyAdminsMakeTeamsAtFirst(t *testing.T) {
	s, ctx := testService(t)
	admin, _ := s.admin(t, ctx)
	person, _ := s.account(t, ctx)
	s.set(t, func(*signinrules.Rules) {})
	for id, want := range map[string]bool{admin: true, person: false} {
		if may, err := s.MayCreateTeam(ctx, id); err != nil || may != want {
			t.Fatalf("%s: %v %v", id, may, err)
		}
	}
	s.set(t, func(r *signinrules.Rules) { r.TeamCreation = signinrules.TeamsByEveryone })
	if may, err := s.MayCreateTeam(ctx, person); err != nil || !may {
		t.Fatalf("everyone: %v %v", may, err)
	}
}
