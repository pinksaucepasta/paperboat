package browseraccess

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/retention"
)

// Rehearsal 2026-12-07 22:40Z: once an account held 128 live browser sessions (24 h idle lifetime, a canary signing in
// every few minutes), every further sign-in was refused with ErrCapacity, which the API answered 503
// authorization_unavailable. A sign-in past the bound now revokes the least recently used session and succeeds.
func TestSignInPastSessionBoundEvictsLeastRecentlyUsedPostgres(t *testing.T) {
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
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, session, tunnel, route, machine := "usr_lru_"+suffix, "ses_lru_"+suffix, "tun_lru_"+suffix, "rte_lru_"+suffix, "host_lru_"+suffix
	host := "00000000-0000-8000-8000-" + suffix[len(suffix)-12:] + ".tunnels.example.test"
	start := time.Now().UTC().Truncate(time.Microsecond)
	now := start
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner)
	defer store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,'session-host','linux','amd64','/workspace','offline','released')`, machine, owner, "env_"+suffix)
	exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at) VALUES($1,$2,$3,$4,$5)`, session, owner, "hash_"+suffix, "csrf_"+suffix, start.Add(48*time.Hour))
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at) VALUES($1,$2,$1,'active','private',3,$3,$4,$5,$2,$6,$6)`, tunnel, owner, "endpoint_00000000-0000-4000-8000-"+suffix[len(suffix)-12:], "https://"+host, machine, start)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'web','http','catch_all','http','127.0.0.1:3000',7,'active',$3,$3,$4,$4)`, route, tunnel, owner, start)
	s, err := NewService(store, "https://login.example.test")
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	p := config.DefaultBrowserSessions()
	p.ResourceAbsoluteLifetime = 30 * 24 * time.Hour
	p.ResourceIdleLifetime = 24 * time.Hour
	if err = s.ConfigureSessions(p); err != nil {
		t.Fatal(err)
	}
	// One visitor signing in 130 times: lift the per-visitor Begin limiter, which is not what this test is about.
	s.ConfigureBegin(config.RateLimits{BrowserBeginPerMinute: 1000000, BrowserBeginBurst: 1000000, BrowserBeginGlobalPerMinute: 1000000, BrowserBeginGlobalBurst: 1000000, BrowserBeginMaxLive: 20000, MaxClients: 100000})
	mint := func() RedeemResult {
		t.Helper()
		begin, e := s.Begin(ctx, BeginRequest{Host: host, ReturnPath: "/"})
		if e != nil {
			t.Fatal(e)
		}
		issued, e := s.Issue(ctx, IssueRequest{TransactionID: begin.TransactionID, Principal: auth.Session{ID: session, UserID: owner}})
		if e != nil {
			t.Fatal(e)
		}
		r, e := s.Redeem(ctx, RedeemRequest{TransactionID: begin.TransactionID, State: begin.State, Handoff: issued.Handoff, Host: host, Origin: begin.LoginOrigin})
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	authorize := func(token string) error {
		_, e := s.Authorize(ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route})
		return e
	}
	var tokens []string
	for i := 0; i < maxBrowserSessionsPerAccount+2; i++ {
		now = start.Add(time.Duration(i) * time.Second)
		tokens = append(tokens, mint().Token)
	}
	// Two sign-ins past the bound evicted the two oldest sessions.
	now = now.Add(time.Second)
	if err := authorize(tokens[0]); err == nil {
		t.Fatal("first session survived although two newer sign-ins exceeded the bound before it was used again")
	}
	if err := authorize(tokens[len(tokens)-1]); err != nil {
		t.Fatalf("newest session refused: %v", err)
	}
	var active int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.browser_access_sessions WHERE account_id=$1 AND revoked_at IS NULL AND expires_at>$2`, owner, now).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != maxBrowserSessionsPerAccount {
		t.Fatalf("active sessions=%d, want %d", active, maxBrowserSessionsPerAccount)
	}
	// A recently used session is kept over an older-issued idle one.
	if err := authorize(tokens[2]); err != nil {
		t.Fatalf("session 2 refused before eviction: %v", err)
	}
	now = now.Add(time.Second)
	mint()
	if err := authorize(tokens[2]); err != nil {
		t.Fatalf("recently used session evicted: %v", err)
	}
	if err := authorize(tokens[3]); err == nil {
		t.Fatal("least recently used session survived the bound")
	}
	// Retention keeps a session that was only idle, since a page may still hold a stream on it, and deletes one whose
	// sign-in ended more than a day ago.
	rowsAfterRetention := func(set string) (left int) {
		t.Helper()
		exec(`UPDATE paperboat.browser_access_sessions SET `+set+` WHERE account_id=$1 AND revoked_at IS NULL`, owner)
		if _, err := retention.Run(ctx, store, config.Default().Retention); err != nil {
			t.Fatal(err)
		}
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.browser_access_sessions WHERE account_id=$1`, owner).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left
	}
	if left := rowsAfterRetention(`expires_at=now()-interval '25 hours'`); left == 0 {
		t.Fatal("cleanup deleted sessions that were only idle")
	}
	if left := rowsAfterRetention(`absolute_expires_at=now()-interval '25 hours'`); left != 0 {
		t.Fatalf("%d browser session rows left after cleanup", left)
	}
}
