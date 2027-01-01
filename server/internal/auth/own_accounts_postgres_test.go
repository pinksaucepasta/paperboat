package auth

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestSignInsGroupingPagingAndExpiryPostgres(t *testing.T) {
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
	t.Cleanup(func() { _ = store.Close() })
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	auditWriter := audit.NewWriter(store)
	s := NewService(store, auditWriter, FakeSignInVerifier{}, []string{"sign-ins-test-key"}, true)
	s.UseOwnAccounts()
	devices := NewDeviceService(store, auditWriter, config.Default().CLIAuth, []string{"sign-ins-test-key"})
	devices.UseOwnAccounts()

	suffix := fmt.Sprint(time.Now().UnixNano())
	userID := "usr_signins_" + suffix
	otherID := "usr_signins_other_" + suffix
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.cli_client_sessions WHERE user_id IN ($1,$2)`, userID, otherID)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.sessions WHERE user_id IN ($1,$2)`, userID, otherID)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, userID, otherID)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, userID, otherID)

	addBrowser := func(uid, id, client, addr string, created, seen, expires time.Time, revoked bool) {
		t.Helper()
		var revokedAt *time.Time
		if revoked {
			revokedAt = &created
		}
		exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,client,address,created_at,last_seen_at,expires_at,revoked_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			id, uid, "sh_"+id, "ch_"+id, client, addr, created, seen, expires, revokedAt)
	}
	addCLI := func(uid, id, label string, created, used, refreshExpires time.Time) {
		t.Helper()
		exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,last_used_at)
VALUES($1,$2,'pb',$3,'desktop','linux',ARRAY['machines:read'],'active',$4,$4,$5)`, id, uid, label, created, used)
		exec(`INSERT INTO paperboat.cli_refresh_tokens(token_hash,cli_client_session_id,state,expires_at,created_at)
VALUES($1,$2,'active',$3,$4)`, "rt_"+id, id, refreshExpires, created)
	}

	// Current browser is older than the 9 other "Chrome on Linux" sessions, and shares their client label.
	current := "sess_cur_" + suffix
	addBrowser(userID, current, "Chrome on Linux", "203.0.113.1", now.Add(-10*24*time.Hour), now.Add(-5*24*time.Hour), now.Add(20*24*time.Hour), false)

	var newestChromeID string
	for i := 1; i <= 9; i++ {
		id := fmt.Sprintf("sess_chrome_%d_%s", i, suffix)
		if i == 9 {
			newestChromeID = id
		}
		seen := now.Add(-time.Duration(10-i) * time.Hour)
		addBrowser(userID, id, "Chrome on Linux", fmt.Sprintf("198.51.100.%d", i), seen.Add(-time.Hour), seen, now.Add(29*24*time.Hour), false)
	}

	// Expired browser, revoked browser, expired CLI refresh, and own-accounts lifetime-expired CLI (created 31d ago).
	addBrowser(userID, "sess_exp_"+suffix, "Old Browser", "192.0.2.1", now.Add(-40*24*time.Hour), now.Add(-35*24*time.Hour), now.Add(-time.Minute), false)
	addBrowser(userID, "sess_rev_"+suffix, "Revoked Browser", "192.0.2.2", now.Add(-2*24*time.Hour), now.Add(-2*24*time.Hour), now.Add(28*24*time.Hour), true)
	addCLI(userID, "cli_exp_rt_"+suffix, "Expired Refresh CLI", now.Add(-5*24*time.Hour), now.Add(-4*24*time.Hour), now.Add(-time.Minute))
	addCLI(userID, "cli_exp_age_"+suffix, "Expired Age CLI", now.Add(-31*24*time.Hour), now.Add(-time.Hour), now.Add(59*24*time.Hour))

	// Another user's matching session must never be listed or revoked.
	otherChrome := "sess_other_" + suffix
	addBrowser(otherID, otherChrome, "Chrome on Linux", "192.0.2.99", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(29*24*time.Hour), false)

	// 10 more distinct active groups so total = 1 (current) + 1 (Chrome x9) + 10 = 12 across two pages of 10.
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("sess_grp_%02d_%s", i, suffix)
		seen := now.Add(-time.Duration(20+i) * time.Hour)
		addBrowser(userID, id, fmt.Sprintf("Firefox %02d on macOS", i), fmt.Sprintf("203.0.113.%d", 10+i), seen.Add(-time.Hour), seen, now.Add(25*24*time.Hour), false)
	}
	// One active CLI session sharing "Chrome on Linux" would also be grouped and revoked; keep a separate active CLI group too?
	// Let's keep total at 12 and verify both pages cover every group exactly once.
	page1, total1, err := s.SignIns(ctx, userID, current, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total1 != 12 || len(page1) != 10 {
		t.Fatalf("page1: got %d rows total %d, want 10 and 12", len(page1), total1)
	}
	if page1[0].ID != current || !page1[0].Current || page1[0].Count != 1 {
		t.Fatalf("current must be first on its own: %+v", page1[0])
	}
	if page1[1].ID != newestChromeID || page1[1].Current || page1[1].Count != 9 || page1[1].Address != "198.51.100.9" {
		t.Fatalf("chrome group mismatch: %+v", page1[1])
	}
	page2, total2, err := s.SignIns(ctx, userID, current, 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total2 != 12 || len(page2) != 2 {
		t.Fatalf("page2: got %d rows total %d, want 2 and 12", len(page2), total2)
	}
	// Past the end and an empty user both return total and zero rows from the single query.
	past, totalPast, err := s.SignIns(ctx, userID, current, 10, 990)
	if err != nil {
		t.Fatal(err)
	}
	if totalPast != 12 || len(past) != 0 {
		t.Fatalf("past end: got %d rows total %d, want 0 and 12", len(past), totalPast)
	}
	empty, totalEmpty, err := s.SignIns(ctx, "usr_nobody_"+suffix, "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if totalEmpty != 0 || len(empty) != 0 {
		t.Fatalf("empty user: got %d rows total %d, want 0 and 0", len(empty), totalEmpty)
	}
	seenIDs := map[string]bool{}
	for _, row := range append(page1, page2...) {
		if seenIDs[row.ID] {
			t.Fatalf("duplicate row across pages: %s", row.ID)
		}
		if row.Client == "Old Browser" || row.Client == "Revoked Browser" || row.Client == "Expired Refresh CLI" || row.Client == "Expired Age CLI" {
			t.Fatalf("expired or revoked session listed: %+v", row)
		}
		seenIDs[row.ID] = true
	}
	if len(seenIDs) != 12 {
		t.Fatalf("distinct rows across pages = %d, want 12", len(seenIDs))
	}

	// Refuses ending the current session as a group.
	if err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		found, err := devices.EndSignInGroupTx(ctx, tx, userID, current, current)
		if err != nil {
			return err
		}
		if found {
			t.Fatal("EndSignInGroupTx accepted the current session")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Ending the Chrome group revokes all 9 non-current Chrome sessions for userID, keeps current, other groups, and otherID.
	if err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		found, err := devices.EndSignInGroupTx(ctx, tx, userID, current, newestChromeID)
		if err != nil {
			return err
		}
		if !found {
			t.Fatal("EndSignInGroupTx did not find Chrome group")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	after, totalAfter, err := s.SignIns(ctx, userID, current, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if totalAfter != 11 || len(after) != 11 || after[0].ID != current {
		t.Fatalf("after group revoke: got %d rows total %d first=%+v, want 11 with current first", len(after), totalAfter, after[0])
	}
	for _, row := range after[1:] {
		if row.Client == "Chrome on Linux" {
			t.Fatalf("non-current Chrome session survived group revoke: %+v", row)
		}
	}
	var otherRevoked bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT revoked_at IS NOT NULL FROM paperboat.sessions WHERE id=$1`, otherChrome).Scan(&otherRevoked); err != nil || otherRevoked {
		t.Fatalf("other user's session affected: revoked=%v err=%v", otherRevoked, err)
	}
}
