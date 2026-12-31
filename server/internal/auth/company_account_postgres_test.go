package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func companyAuth(t *testing.T) (*db.DB, *Service, string) {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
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
	return store, NewService(store, nil, FakeSignInVerifier{}, []string{"test-company-key"}, true), fmt.Sprint(time.Now().UnixNano())
}

// callback signs in as whoever the hosted sign-in says, with the account open in the browser.
func callback(s *Service, profile SignInProfile, open string) (User, Session, error) {
	service := *s
	service.verifier = sessionLogoutVerifier{profile: profile}
	return service.VerifyCallback(context.Background(), CallbackInput{Code: "code", User: open})
}

// A company sign-in made the account: the hosted sign-in finds it by the same confirmed address, once, and by no other. It is
// the person's own from then on, and who used it before is signed out.
func TestPostgresHostedSignInFindsACompanyAccount(t *testing.T) {
	store, s, x := companyAuth(t)
	ctx := context.Background()
	email := "worker" + x + "@example.test"
	var id string
	var before Session
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if id, _, err = CreateAccountTx(ctx, tx, NewAccount{Email: email, Name: "Worker", Invited: true, Method: "company"}); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE users SET made_by_company='team' WHERE id=$1`, id); err != nil {
			return err
		}
		before, err = s.CreateCompanySessionTx(ctx, tx, id, "team")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	open := func(session Session) (open bool) {
		t.Helper()
		if err := store.Pool().QueryRow(ctx, `SELECT revoked_at IS NULL FROM paperboat.sessions WHERE id=$1`, session.ID).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open
	}
	login := func(subject, email string, confirmed bool) (User, Session, error) {
		return callback(s, SignInProfile{Subject: subject + x, Email: email, EmailVerified: confirmed}, "")
	}
	var unconfirmed *SignInError
	if _, _, err := login("thief", email, false); !errors.As(err, &unconfirmed) {
		t.Fatalf("an address the provider does not confirm: %v", err)
	}
	var taken *EmailAlreadyRegisteredError
	if _, _, err := login("alias", "worker"+x+"+tag@example.test", true); !errors.As(err, &taken) {
		t.Fatalf("another spelling: %v", err)
	}
	if !open(before) {
		t.Fatal("a refused sign-in ended the session")
	}
	user, own, err := login("worker", email, true)
	if err != nil || user.ID != id || !user.EmailVerified {
		t.Fatalf("the person's own sign-in: %+v %v", user, err)
	}
	if open(before) || !open(own) {
		t.Fatal("only the person's own session goes on")
	}
	if user, _, err = login("worker", email, true); err != nil || user.ID != id || !open(own) {
		t.Fatalf("again: %+v %v", user, err)
	}
	if _, _, err = login("second", email, true); !errors.As(err, &taken) {
		t.Fatalf("a second identity for the address: %v", err)
	}
}

// A company with SAML behind the hosted sign-in may say any address too: it opens the accounts it made, and no other.
func TestPostgresSAMLOpensOnlyAccountsItMade(t *testing.T) {
	store, s, x := companyAuth(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	own := func(who string) User {
		t.Helper()
		user, _, err := callback(s, SignInProfile{Subject: who + x, Email: who + x + "@example.test", EmailVerified: true}, "")
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	anna, operator := own("anna"), own("operator")
	exec(`UPDATE paperboat.users SET role='operations' WHERE id=$1`, operator.ID)
	team, org := "saml-"+x, "org_"+x
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name,workos_organization_id) VALUES($1,$2,1,'Acme',$3)`, team, anna.ID, org)
	connection := func(id string) {
		t.Helper()
		exec(`INSERT INTO paperboat.team_identity_state(team_id,connections) VALUES($1,jsonb_build_array(jsonb_build_object('id',$2::text,'state','active')))
 ON CONFLICT (team_id) DO UPDATE SET connections=EXCLUDED.connections`, team, id)
	}
	connection("conn_1" + x)
	saml := func(subject, who, open string) (User, error) {
		user, _, err := callback(s, SignInProfile{Subject: subject + x, Email: who + x + "@example.test", EmailVerified: true, AuthenticationMethod: "SSO", OrganizationID: org}, open)
		return user, err
	}
	first := func(what, subject, who, open string) {
		t.Helper()
		if user, err := saml(subject, who, open); !errors.Is(err, ErrCompanyAccountFirst) {
			t.Fatalf("%s: %+v %v", what, user, err)
		}
	}
	// The hosted sign-in links the company to the account of the address by itself, or comes with a new identity for it.
	first("the owner", "anna", "anna", "")
	first("the owner, as somebody new", "evil", "anna", "")
	first("a server operator", "operator", "operator", "")
	first("the owner, for somebody else who is signed in", "anna", "anna", operator.ID)
	if user, err := saml("anna", "anna", anna.ID); err != nil || user.ID != anna.ID || !user.EmailVerified {
		t.Fatalf("anna, signed in: %+v %v", user, err)
	}
	first("anna connected once, and signed out", "anna", "anna", "")

	lisa, err := saml("lisa", "lisa", "")
	if err != nil || lisa.EmailVerified {
		t.Fatalf("a new person: %+v %v", lisa, err)
	}
	if user, err := saml("lisa", "lisa", ""); err != nil || user.ID != lisa.ID || user.EmailVerified {
		t.Fatalf("the company opens the account it made: %+v %v", user, err)
	}
	connection("conn_2" + x)
	first("another connection of the same team", "lisa", "lisa", "")
	exec(`UPDATE paperboat.team_identity_state SET connections='[]' WHERE team_id=$1`, team)
	first("no connection", "lisa", "lisa", "")
	connection("conn_1" + x)
	if user := own("lisa"); user.ID != lisa.ID || !user.EmailVerified {
		t.Fatalf("lisa's own sign-in: %+v", user)
	}
	first("lisa's own account now", "lisa", "lisa", "")
}
