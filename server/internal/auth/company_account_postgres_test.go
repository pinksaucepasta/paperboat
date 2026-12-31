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

// A company sign-in made the account: the hosted sign-in finds it by the same confirmed address, once, and by no other.
func TestPostgresHostedSignInFindsACompanyAccount(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	x := fmt.Sprint(time.Now().UnixNano())
	email := "worker" + x + "@example.test"
	var id string
	if err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		id, _, err = CreateAccountTx(ctx, tx, NewAccount{Email: email, Name: "Worker", Proven: true, Invited: true, Method: "company"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s := NewService(store, nil, FakeSignInVerifier{}, []string{"test-company-key"}, true)
	login := func(subject, email string, confirmed bool) (User, error) {
		service := *s
		service.verifier = sessionLogoutVerifier{profile: SignInProfile{Subject: subject + x, Email: email, EmailVerified: confirmed}}
		user, _, err := service.VerifyCallback(ctx, CallbackInput{Code: "code"})
		return user, err
	}
	var unconfirmed *SignInError
	if _, err = login("thief", email, false); !errors.As(err, &unconfirmed) {
		t.Fatalf("an address the provider does not confirm: %v", err)
	}
	var taken *EmailAlreadyRegisteredError
	if _, err = login("alias", "worker"+x+"+tag@example.test", true); !errors.As(err, &taken) {
		t.Fatalf("another spelling: %v", err)
	}
	if user, err := login("worker", email, true); err != nil || user.ID != id {
		t.Fatalf("the person's own sign-in: %+v %v", user, err)
	}
	if user, err := login("worker", email, true); err != nil || user.ID != id {
		t.Fatalf("again: %+v %v", user, err)
	}
	if _, err = login("second", email, true); !errors.As(err, &taken) {
		t.Fatalf("a second identity for the address: %v", err)
	}
}
