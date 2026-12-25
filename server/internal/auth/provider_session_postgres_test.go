package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

const refreshTestKey = "refresh-lock-encryption-key"

// lockCheckingRefresher fails the test if the session row is locked while WorkOS is called.
type lockCheckingRefresher struct {
	store  *db.DB
	before SignInProfile
	calls  atomic.Int32
	during func(t *testing.T) // runs inside the provider call
	result func() (SignInProfile, error)
	t      *testing.T
}

func (v *lockCheckingRefresher) VerifyCallback(context.Context, CallbackInput) (SignInProfile, error) {
	return v.before, nil
}

func (v *lockCheckingRefresher) RefreshSession(ctx context.Context, _ string) (SignInProfile, error) {
	v.calls.Add(1)
	tx, err := v.store.SQL().BeginTx(ctx, nil)
	if err != nil {
		v.t.Error(err)
		return SignInProfile{}, err
	}
	// Not NOWAIT: another caller's lease attempt may hold the row lock for one statement
	// (a READ COMMITTED UPDATE locks the newest row version to recheck it). A lock held
	// across this call never ends while it runs, so the bounded wait still fails then.
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		v.t.Error(err)
	}
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM paperboat.sessions WHERE workos_subject=$1 FOR UPDATE`, v.before.Subject).Scan(&one); err != nil {
		v.t.Errorf("session row locked during the WorkOS call: %v", err)
	}
	_ = tx.Rollback()
	if v.during != nil {
		v.during(v.t)
	}
	time.Sleep(200 * time.Millisecond)
	return v.result()
}

func newRefreshLockService(t *testing.T, result func(p SignInProfile) (SignInProfile, error)) (*Service, *lockCheckingRefresher, *db.DB, string) {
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
	t.Cleanup(func() { store.Close() })
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	before := SignInProfile{Subject: fmt.Sprintf("workos_refresh_lock_%d", now.UnixNano()), Email: fmt.Sprintf("lock-%d@test.invalid", now.UnixNano()), EmailVerified: true, SessionID: "session_lock", RefreshToken: "before-refresh", AccessExpiresAt: now.Add(9 * time.Second)}
	v := &lockCheckingRefresher{store: store, before: before, t: t}
	v.result = func() (SignInProfile, error) { return result(before) }
	s := NewService(store, audit.NewWriter(store), v, []string{"refresh-lock-test-key"}, false)
	s.RequireProviderSessions(refreshTestKey)
	user, session, err := s.VerifyCallback(ctx, CallbackInput{Code: "first"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, user.ID) })
	return s, v, store, session.Token
}

func rotated(p SignInProfile) (SignInProfile, error) {
	p.RefreshToken, p.AccessExpiresAt = "after-refresh", time.Now().Add(time.Hour)
	return p, nil
}

func authenticate(s *Service, token string) error {
	request := httptest.NewRequest(http.MethodGet, "http://dashboard.example.test/v1/me", nil)
	request.AddCookie(&http.Cookie{Name: DevSessionCookieName, Value: token})
	_, _, err := s.AuthenticateRequest(context.Background(), request)
	return err
}

func storedRefreshToken(t *testing.T, store *db.DB, subject string) string {
	var ciphertext []byte
	var revoked sql.NullTime
	if err := store.SQL().QueryRow(`SELECT workos_refresh_token_ciphertext, revoked_at FROM paperboat.sessions WHERE workos_subject=$1`, subject).Scan(&ciphertext, &revoked); err != nil {
		t.Fatal(err)
	}
	if revoked.Valid {
		t.Fatal("session revoked")
	}
	plain, err := secrets.Decrypt(refreshTestKey, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

func TestWorkOSRefreshConcurrentSingleCallPostgres(t *testing.T) {
	s, v, store, token := newRefreshLockService(t, rotated)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = authenticate(s, token) }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if n := v.calls.Load(); n != 1 {
		t.Fatalf("WorkOS refresh calls = %d, want 1", n)
	}
	if got := storedRefreshToken(t, store, v.before.Subject); got != "after-refresh" {
		t.Fatal("rotated refresh token not stored")
	}
}

func TestWorkOSRefreshFailureHoldsNoLockPostgres(t *testing.T) {
	s, v, store, token := newRefreshLockService(t, func(SignInProfile) (SignInProfile, error) {
		return SignInProfile{}, errors.New("workos down")
	})
	// The access token is still valid for a few seconds, so a provider outage is tolerated.
	if err := authenticate(s, token); err != nil {
		t.Fatal(err)
	}
	if v.calls.Load() != 2 {
		t.Fatalf("WorkOS calls = %d, want 2 (one retry)", v.calls.Load())
	}
	if got := storedRefreshToken(t, store, v.before.Subject); got != "before-refresh" {
		t.Fatal("refresh token changed on a failed refresh")
	}
	var leased bool
	if err := store.SQL().QueryRow(`SELECT refresh_lease_holder IS NOT NULL FROM paperboat.sessions WHERE workos_subject=$1`, v.before.Subject).Scan(&leased); err != nil || leased {
		t.Fatalf("refresh lease kept after a failed refresh: leased=%v err=%v", leased, err)
	}
}

// Two server processes (two Services, one database) refresh one session at once: the
// lease lets exactly one call WorkOS, nobody is signed out, both see the new token.
func TestWorkOSRefreshTwoServersSingleCallPostgres(t *testing.T) {
	s, v, store, token := newRefreshLockService(t, rotated)
	other := NewService(store, audit.NewWriter(store), v, []string{"refresh-lock-test-key"}, false)
	other.RequireProviderSessions(refreshTestKey)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		server := s
		if i%2 == 1 {
			server = other
		}
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = authenticate(server, token) }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if n := v.calls.Load(); n != 1 {
		t.Fatalf("WorkOS refresh calls = %d, want 1", n)
	}
	if got := storedRefreshToken(t, store, v.before.Subject); got != "after-refresh" {
		t.Fatal("rotated refresh token not stored")
	}
}

// A lease holder that crashed mid-refresh blocks others only until its lease expires.
func TestWorkOSRefreshCrashedLeaseExpiresPostgres(t *testing.T) {
	s, v, store, token := newRefreshLockService(t, rotated)
	if _, err := store.SQL().Exec(`UPDATE paperboat.sessions SET refresh_lease_until=now()+interval '1 second', refresh_lease_holder='crashed' WHERE workos_subject=$1`, v.before.Subject); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := authenticate(s, token); err != nil {
		t.Fatal(err)
	}
	if v.calls.Load() != 1 || time.Since(started) < 900*time.Millisecond {
		t.Fatalf("calls=%d after %v: want one call after the crashed lease expired", v.calls.Load(), time.Since(started))
	}
	if got := storedRefreshToken(t, store, v.before.Subject); got != "after-refresh" {
		t.Fatal("rotated refresh token not stored")
	}
}

// The token is rotated behind this server's back while it waits on WorkOS: the stored
// rotation wins, and a refusal for the superseded token does not revoke the session.
func TestWorkOSRefreshLostRaceKeepsStoredTokenPostgres(t *testing.T) {
	invalid := func(SignInProfile) (SignInProfile, error) { return SignInProfile{}, ErrProviderSessionEnded }
	for name, result := range map[string]func(SignInProfile) (SignInProfile, error){
		"success": rotated, "invalid": invalid,
	} {
		t.Run(name, func(t *testing.T) {
			s, v, store, token := newRefreshLockService(t, result)
			v.during = func(t *testing.T) {
				rotateAsOtherServer(t, store, v.before.Subject)
			}
			if err := authenticate(s, token); err != nil {
				t.Fatal(err)
			}
			if got := storedRefreshToken(t, store, v.before.Subject); got != "other-server-refresh" {
				t.Fatal("lost compare-and-set overwrote the other server's rotation")
			}
		})
	}
}

func rotateAsOtherServer(t *testing.T, store *db.DB, subject string) {
	other, err := secrets.Encrypt(refreshTestKey, "other-server-refresh")
	if err != nil {
		t.Error(err)
		return
	}
	if _, err := store.SQL().Exec(`UPDATE paperboat.sessions SET workos_refresh_token_ciphertext=$1, workos_access_expires_at=now()+interval '1 hour', version=version+1 WHERE workos_subject=$2`, other, subject); err != nil {
		t.Error(err)
	}
}
