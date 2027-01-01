package operatorauth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys/passkeystest"
)

// An operator of the hosted service, who is no account: offered once after the code, added, signed in with, removed.
func TestAnOperatorSignsInWithAPasskey(t *testing.T) {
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
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	const password, origin = "a sufficiently long operator password", "https://admin.example.test"
	encoded, err := credentials.HashPassword(ctx, password)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("op_passkey_%d", time.Now().UnixNano())
	email := id + "@example.test"
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$2,'admin',$3,'active')`, id, email, encoded); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.announcements WHERE audience_kind='admin' AND audience_value=$1`, id)
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, id)
	})
	now := time.Now()
	s := &Service{Store: store, SecretKey: "test-encryption-key-for-operator-passkeys", Now: func() time.Time { return now }}
	if s.Passkeys, err = passkeys.Admin(origin); err != nil {
		t.Fatal(err)
	}
	first, err := s.Login(ctx, email, password)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := s.EnrollStart(ctx, first.Token, first.CSRF)
	if err != nil {
		t.Fatal(err)
	}
	// Each code works once, so the clock goes on before the next.
	code := func() string {
		now = now.Add(credentials.TOTPPeriod * time.Second)
		text, err := credentials.TOTPCode(enrollment.Secret, now)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	recovery, _, err := s.EnrollConfirm(ctx, first.Token, first.CSRF, code())
	if err != nil {
		t.Fatal(err)
	}
	lost, err := s.Login(ctx, email, password)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.Verify(ctx, lost.Token, lost.CSRF, recovery[0]); err != nil || out.Passkeys == nil || out.Passkeys.Offer != nil {
		t.Fatalf("after a recovery code nothing is offered: %+v %v", out.Passkeys, err)
	}
	second, err := s.Login(ctx, email, password)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := s.Verify(ctx, second.Token, second.CSRF, code())
	if err != nil || verified.Passkeys == nil || verified.Passkeys.Offer == nil {
		t.Fatalf("the offer after the code: %+v %v", verified, err)
	}
	key := passkeystest.New(origin)
	response := key.Make(verified.Passkeys.Offer)
	if err = s.AddPasskey(ctx, verified.Token, "wrong csrf", response, "Chrome on macOS"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("without the CSRF token: %v", err)
	}
	if err = s.AddPasskey(ctx, verified.Token, verified.CSRF, response, "Chrome on macOS"); err != nil {
		t.Fatal(err)
	}
	// An operator who is no account is told in the panel's bell.
	var told int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.announcements WHERE audience_kind='admin' AND audience_value=$1 AND link_url='/settings?tab=me'`, id).Scan(&told); err != nil || told != 1 {
		t.Fatalf("the bell says it %d times: %v", told, err)
	}
	signIn := func() (Session, error) {
		options, err := s.StartPasskeySignIn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s.PasskeySignIn(ctx, key.Use(options))
	}
	session, err := signIn()
	if err != nil || session.MFA != MFAVerified || session.Passkeys == nil || session.Passkeys.Offer != nil || time.Until(session.ExpiresAt) < 7*time.Hour {
		t.Fatalf("sign in with the passkey: %+v %v", session, err)
	}
	list, err := s.PasskeysOf(ctx, session.Token)
	if err != nil || len(list.Passkeys) != 1 || list.Passkeys[0].Name != "Chrome on macOS" || !list.NeedsPassword {
		t.Fatalf("list: %+v %v", list, err)
	}
	if _, err = s.StartPasskey(ctx, session.Token, session.CSRF, "wrong", code()); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a second one with a wrong password: %v", err)
	}
	if _, err = s.StartPasskey(ctx, session.Token, session.CSRF, password, code()); err != nil {
		t.Fatalf("a second one with both: %v", err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.operator_accounts SET status='disabled' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = signIn(); !errors.Is(err, passkeys.ErrRefused) {
		t.Fatalf("a disabled operator: %v", err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.operator_accounts SET status='active' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if session, err = signIn(); err != nil {
		t.Fatal(err)
	}
	if err = s.RemovePasskey(ctx, session.Token, session.CSRF, list.Passkeys[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err = signIn(); !errors.Is(err, passkeys.ErrRefused) {
		t.Fatalf("a removed passkey: %v", err)
	}
}
