package operatorauth

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

// The second factor end to end: enrol, a pending session is useless, a code works once, recovery codes work once,
// five wrong codes lock the operator and end the pending sessions, and recovery codes can be replaced only with a
// fresh authenticator code.
func TestOperatorSecondFactorLifecycle(t *testing.T) {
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
	stamp := time.Now().UnixNano()
	email, password := fmt.Sprintf("mfa-%d@example.test", stamp), "a sufficiently long operator password"
	encoded, err := credentials.HashPassword(context.Background(), password)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("op_mfa_%d", stamp)
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$2,'admin',$3,'active')`, id, email, encoded); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, id) // sessions, totp and codes cascade
	})
	s := &Service{Store: store, SecretKey: "test-encryption-key-for-operator-mfa"}

	// First sign-in: the password alone gives a pending session that must enrol.
	first, err := s.Login(ctx, email, password)
	if err != nil || first.MFA != MFAEnroll {
		t.Fatalf("first login: %+v %v", first, err)
	}
	if _, err = s.Authenticate(ctx, first.Token, "", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a pending session must not authenticate: %v", err)
	}
	if _, state, err := s.AuthenticatePending(ctx, first.Token, "", false); err != nil || state != MFAEnroll {
		t.Fatalf("pending state %q %v", state, err)
	}
	if _, err = s.EnrollStart(ctx, first.Token, "wrong csrf"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("enrol needs the csrf token: %v", err)
	}
	if _, _, err = s.EnrollConfirm(ctx, first.Token, first.CSRF, "123456"); !errors.Is(err, ErrMFAState) {
		t.Fatalf("confirm before start: %v", err)
	}
	enrollment, err := s.EnrollStart(ctx, first.Token, first.CSRF)
	if err != nil || enrollment.Secret == "" || len(enrollment.URI) < 40 {
		t.Fatalf("start: %+v %v", enrollment, err)
	}
	var stored []byte
	if err = store.SQL().QueryRowContext(ctx, `SELECT secret_cipher FROM paperboat.operator_totp WHERE operator_id=$1`, id).Scan(&stored); err != nil || string(stored) == enrollment.Secret || len(stored) < 30 {
		t.Fatalf("the secret must be stored encrypted: %v", err)
	}
	if _, _, err = s.EnrollConfirm(ctx, first.Token, first.CSRF, "000000"); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("wrong confirm code: %v", err)
	}
	clock := time.Now()
	s.Now = func() time.Time { return clock }
	code, _ := credentials.TOTPCode(enrollment.Secret, clock)
	codes, full, err := s.EnrollConfirm(ctx, first.Token, first.CSRF, code)
	if err != nil || len(codes) != credentials.RecoveryCodeCount {
		t.Fatalf("confirm: %d codes %v", len(codes), err)
	}
	// Whoever knew the pending session's token has nothing now.
	renewed := func(pending, full Session) {
		t.Helper()
		if _, _, err := s.AuthenticatePending(ctx, pending.Token, "", false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("the pending token after the code: %v", err)
		}
		if _, err := s.Authenticate(ctx, full.Token, pending.CSRF, true); !errors.Is(err, ErrInvalid) {
			t.Fatalf("the pending CSRF value after the code: %v", err)
		}
	}
	renewed(first, full)
	first = full
	if _, err = s.Authenticate(ctx, first.Token, first.CSRF, true); err != nil {
		t.Fatalf("a confirmed session is complete: %v", err)
	}
	var expires time.Time
	if err = store.SQL().QueryRowContext(ctx, `SELECT expires_at FROM paperboat.operator_sessions WHERE token_hash=$1`, credentials.Hash(first.Token)).Scan(&expires); err != nil || time.Until(expires) < 7*time.Hour {
		t.Fatalf("the complete session lasts hours, not the pending quarter hour: %v %v", expires, err)
	}
	if _, err = s.EnrollStart(ctx, first.Token, first.CSRF); !errors.Is(err, ErrMFAState) {
		t.Fatalf("an enrolled operator cannot start enrolment again: %v", err)
	}

	// Next sign-in: verify. The code the enrolment spent is a replay; the next step's code works.
	second, err := s.Login(ctx, email, password)
	if err != nil || second.MFA != MFAVerify {
		t.Fatalf("second login: %+v %v", second, err)
	}
	if _, err = s.Verify(ctx, second.Token, second.CSRF, code); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("replay of a used code: %v", err)
	}
	clock = clock.Add(credentials.TOTPPeriod * time.Second)
	next, _ := credentials.TOTPCode(enrollment.Secret, clock)
	if full, err = s.Verify(ctx, second.Token, second.CSRF, next); err != nil {
		t.Fatalf("verify: %v", err)
	}
	renewed(second, full)
	second = full
	if _, err = s.Authenticate(ctx, second.Token, "", false); err != nil {
		t.Fatalf("verified session: %v", err)
	}
	if _, err = s.Verify(ctx, second.Token, second.CSRF, next); !errors.Is(err, ErrMFAState) {
		t.Fatalf("a complete session has nothing to verify: %v", err)
	}

	// A recovery code opens a pending session once.
	third, _ := s.Login(ctx, email, password)
	if third, err = s.Verify(ctx, third.Token, third.CSRF, codes[0]); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	fourth, _ := s.Login(ctx, email, password)
	if _, err = s.Verify(ctx, fourth.Token, fourth.CSRF, codes[0]); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a recovery code works once: %v", err)
	}

	// Recovery codes are replaced only from a complete session with a fresh authenticator code; the old ones die.
	if _, err = s.RegenerateRecoveryCodes(ctx, fourth.Token, fourth.CSRF, "000000"); !errors.Is(err, ErrMFAState) {
		t.Fatalf("regenerate from a pending session: %v", err)
	}
	if _, err = s.RegenerateRecoveryCodes(ctx, third.Token, third.CSRF, "000000"); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("regenerate with a wrong code: %v", err)
	}
	clock = clock.Add(credentials.TOTPPeriod * time.Second)
	fresh, _ := credentials.TOTPCode(enrollment.Secret, clock)
	replaced, err := s.RegenerateRecoveryCodes(ctx, third.Token, third.CSRF, fresh)
	if err != nil || len(replaced) != credentials.RecoveryCodeCount || replaced[0] == codes[0] {
		t.Fatalf("regenerate: %v %v", replaced, err)
	}
	sixth, _ := s.Login(ctx, email, password)
	if _, err = s.Verify(ctx, sixth.Token, sixth.CSRF, codes[1]); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("an old recovery code must be dead after regeneration: %v", err)
	}
	if sixth, err = s.Verify(ctx, sixth.Token, sixth.CSRF, replaced[0]); err != nil {
		t.Fatalf("a new recovery code works: %v", err)
	}

	// Changing the password needs the present one and a fresh code together, and ends the other sessions.
	changed := "another sufficiently long password"
	clock = clock.Add(credentials.TOTPPeriod * time.Second)
	fresh, _ = credentials.TOTPCode(enrollment.Secret, clock)
	if err = s.ChangePassword(ctx, third.Token, third.CSRF, "not the password", changed, fresh); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a wrong present password: %v", err)
	}
	if err = s.ChangePassword(ctx, third.Token, third.CSRF, password, changed, "000000"); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a wrong code: %v", err)
	}
	if err = s.ChangePassword(ctx, third.Token, third.CSRF, password, "too short", fresh); !errors.Is(err, ErrPassword) {
		t.Fatalf("a short new password: %v", err)
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE paperboat.operator_totp SET next_secret_cipher=secret_cipher,next_expires_at=now()+interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	if err = s.ChangePassword(ctx, third.Token, third.CSRF, password, changed, fresh); err != nil {
		t.Fatalf("change the password: %v", err)
	}
	if _, err = s.ReplaceConfirm(ctx, third.Token, third.CSRF, fresh); !errors.Is(err, ErrMFAState) {
		t.Fatalf("an authenticator begun with the old password still counts: %v", err)
	}
	if _, err = s.Authenticate(ctx, third.Token, "", false); err != nil {
		t.Fatalf("the session that changed it stays: %v", err)
	}
	if _, err = s.Authenticate(ctx, sixth.Token, "", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the other sessions end: %v", err)
	}
	if _, err = s.Login(ctx, email, password); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the old password is dead: %v", err)
	}
	password = changed

	// A new authenticator counts only once a code of it was entered; until then the present one works on.
	if _, err = s.ReplaceConfirm(ctx, third.Token, third.CSRF, "000000"); !errors.Is(err, ErrMFAState) {
		t.Fatalf("confirm before start: %v", err)
	}
	if _, err = s.ReplaceStart(ctx, third.Token, third.CSRF, fresh); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a used code must not start it: %v", err)
	}
	clock = clock.Add(credentials.TOTPPeriod * time.Second)
	fresh, _ = credentials.TOTPCode(enrollment.Secret, clock)
	nextApp, err := s.ReplaceStart(ctx, third.Token, third.CSRF, fresh)
	if err != nil || nextApp.Secret == "" || nextApp.Secret == enrollment.Secret {
		t.Fatalf("start replacing: %v", err)
	}
	clock = clock.Add(credentials.TOTPPeriod * time.Second)
	old, _ := credentials.TOTPCode(enrollment.Secret, clock)
	if _, err = s.ReplaceConfirm(ctx, third.Token, third.CSRF, old); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a code of the present app must not confirm the next: %v", err)
	}
	seventh, _ := s.Login(ctx, email, password)
	if seventh, err = s.Verify(ctx, seventh.Token, seventh.CSRF, old); err != nil {
		t.Fatalf("the present app works until the next is proven: %v", err)
	}
	proof, _ := credentials.TOTPCode(nextApp.Secret, clock)
	if codes, err = s.ReplaceConfirm(ctx, third.Token, third.CSRF, proof); err != nil || len(codes) != credentials.RecoveryCodeCount {
		t.Fatalf("finish replacing: %d codes %v", len(codes), err)
	}
	if _, err = s.Authenticate(ctx, seventh.Token, "", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the other sessions end with the old app: %v", err)
	}
	clock = clock.Add(credentials.TOTPPeriod * time.Second)
	eighth, _ := s.Login(ctx, email, password)
	stale, _ := credentials.TOTPCode(enrollment.Secret, clock)
	if _, err = s.Verify(ctx, eighth.Token, eighth.CSRF, stale); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("the replaced app is dead: %v", err)
	}
	current, _ := credentials.TOTPCode(nextApp.Secret, clock)
	if _, err = s.Verify(ctx, eighth.Token, eighth.CSRF, current); err != nil {
		t.Fatalf("the new app signs in: %v", err)
	}

	// Five wrong codes in a row lock the operator and end the pending sessions. The correct password in between
	// does not start the count again.
	fifth, _ := s.Login(ctx, email, password)
	for i := range credentials.MaxFailures {
		if i == credentials.MaxFailures-1 {
			if fifth, err = s.Login(ctx, email, password); err != nil {
				t.Fatalf("sign in again before the last guess: %v", err)
			}
		}
		if _, err = s.Verify(ctx, fifth.Token, fifth.CSRF, fmt.Sprintf("00000%d", i)); !errors.Is(err, ErrMFAInvalid) && !errors.Is(err, ErrInvalid) {
			t.Fatalf("wrong code %d: %v", i, err)
		}
	}
	if _, err = s.Login(ctx, email, password); !errors.Is(err, ErrLocked) {
		t.Fatalf("five wrong codes must lock the operator: %v", err)
	}
	if _, err = s.Verify(ctx, fifth.Token, fifth.CSRF, codes[1]); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the pending session must be revoked by the lockout: %v", err)
	}
	var failed, locked int
	store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type='operator.sign_in_failed'`, id).Scan(&failed)
	store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type IN ('operator.authenticator_added','operator.signed_in','operator.recovery_code_used')`, id).Scan(&locked)
	if failed < credentials.MaxFailures || locked != 6 {
		t.Fatalf("audit: %d failed, %d successes", failed, locked)
	}
}

// codeTestOperator is an operator with a confirmed authenticator whose clock the test moves.
func codeTestOperator(t *testing.T) (s *Service, id string, clock *time.Time, code func(time.Time) string) {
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
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	id = fmt.Sprintf("op_check_%d", time.Now().UnixNano())
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$1||'@example.test','admin','unused','active')`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, id)
	})
	const secret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	key := "test-encryption-key-for-operator-mfa"
	sealed, err := secrets.Encrypt(key, secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_totp(operator_id,secret_cipher,confirmed_at) VALUES($1,$2,now())`, id, sealed); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	return &Service{Store: store, SecretKey: key, Now: func() time.Time { return now }}, id, &now, func(at time.Time) string {
		c, err := credentials.TOTPCode(secret, at)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
}

// A signed-in session cannot go on guessing codes: after five wrong ones a right one is refused too, wherever a code is
// asked for, until the lock ends.
func TestWrongCodesLockEveryPlaceThatAsksForOne(t *testing.T) {
	s, id, clock, code := codeTestOperator(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.Store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	token, csrf := "token-"+id, "csrf-"+id
	exec(`INSERT INTO paperboat.operator_sessions(token_hash,csrf_hash,operator_id,expires_at,mfa_pending) VALUES($1,$2,$3,now()+interval '1 hour',false)`, credentials.Hash(token), credentials.Hash(csrf), id)
	if _, err := s.ReplaceStart(ctx, token, csrf, code(*clock)); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(credentials.TOTPPeriod * time.Second)
	for i := range credentials.MaxFailures {
		if _, err := s.RegenerateRecoveryCodes(ctx, token, csrf, "wrong!"); !errors.Is(err, ErrMFAInvalid) {
			t.Fatalf("wrong code %d: %v", i+1, err)
		}
	}
	asks := map[string]func(code string) error{
		"recovery codes": func(code string) error { _, err := s.RegenerateRecoveryCodes(ctx, token, csrf, code); return err },
		"password":       func(code string) error { return s.ChangePassword(ctx, token, csrf, "x", "a new long password", code) },
		"replace start":  func(code string) error { _, err := s.ReplaceStart(ctx, token, csrf, code); return err },
		"replace end":    func(code string) error { _, err := s.ReplaceConfirm(ctx, token, csrf, code); return err },
		"guarded action": func(code string) error { return s.CheckTOTP(ctx, id, code) },
	}
	for name, ask := range asks {
		if err := ask(code(*clock)); !errors.Is(err, ErrLocked) {
			t.Errorf("%s while locked: %v", name, err)
		}
	}
	exec(`UPDATE paperboat.operator_accounts SET locked_until=now()-interval '1 second' WHERE id=$1`, id)
	if _, err := s.RegenerateRecoveryCodes(ctx, token, csrf, code(*clock)); err != nil {
		t.Fatalf("a right code after the lock: %v", err)
	}
}

// An operator says what colleagues see; the session alone is enough, and the change is in the log.
func TestAnOperatorNamesThemselves(t *testing.T) {
	s, id, _, _ := codeTestOperator(t)
	ctx := context.Background()
	token, csrf := "token-"+id, "csrf-"+id
	if _, err := s.Store.SQL().ExecContext(ctx, `INSERT INTO paperboat.operator_sessions(token_hash,csrf_hash,operator_id,expires_at,mfa_pending) VALUES($1,$2,$3,now()+interval '1 hour',false)`, credentials.Hash(token), credentials.Hash(csrf), id); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{" ", "two\nlines", strings.Repeat("a", 81)} {
		if err := s.Rename(ctx, token, csrf, name); !errors.Is(err, ErrName) {
			t.Fatalf("%q as a name: %v", name, err)
		}
	}
	if err := s.Rename(ctx, token, "wrong", "Maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("without the csrf token: %v", err)
	}
	for range 2 {
		if err := s.Rename(ctx, token, csrf, " Maya Chen "); err != nil {
			t.Fatal(err)
		}
	}
	if account, _, err := s.AuthenticatePending(ctx, token, "", false); err != nil || account.Name != "Maya Chen" {
		t.Fatalf("renamed: %+v %v", account, err)
	}
	var events int
	if err := s.Store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type='operator.renamed' AND changes->0->>'after'='Maya Chen'`, id).Scan(&events); err != nil || events != 1 {
		t.Fatalf("%d events for one change: %v", events, err)
	}
}

// A guarded action checks an authenticator code at that moment: the code works once, within one step either side of
// now, never twice and never from an earlier step, a recovery code is not accepted, and wrong codes count against
// the operator's lockout.
func TestCheckTOTPSpendsACurrentCodeOnce(t *testing.T) {
	s, id, now, code := codeTestOperator(t)
	ctx, clock := context.Background(), *now
	var err error
	if err = s.CheckTOTP(ctx, id, code(clock)); err != nil {
		t.Fatalf("a current code: %v", err)
	}
	if err = s.CheckTOTP(ctx, id, code(clock)); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("the same code twice: %v", err)
	}
	if err = s.CheckTOTP(ctx, id, code(clock.Add(-credentials.TOTPPeriod*time.Second))); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a code of an earlier step than the spent one: %v", err)
	}
	if err = s.CheckTOTP(ctx, id, code(clock.Add(credentials.TOTPPeriod*time.Second))); err != nil {
		t.Fatalf("the next step's code is inside the tolerance: %v", err)
	}
	if err = s.CheckTOTP(ctx, id, code(clock.Add(10*credentials.TOTPPeriod*time.Second))); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a code far in the future: %v", err)
	}
	if err = s.CheckTOTP(ctx, id, "abcd-efgh-ijkl-mnop"); !errors.Is(err, ErrMFAInvalid) {
		t.Fatalf("a recovery-code shaped value: %v", err)
	}
	var failures int
	if err = s.Store.SQL().QueryRowContext(ctx, `SELECT failed_attempts FROM paperboat.operator_accounts WHERE id=$1`, id).Scan(&failures); err != nil || failures != 3 {
		t.Fatalf("wrong codes must count against the lockout: %d %v", failures, err)
	}
}
