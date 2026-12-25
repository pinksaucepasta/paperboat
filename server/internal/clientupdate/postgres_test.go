package clientupdate

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Run only against an isolated remote test database. It restores the singleton
// and removes mutable receipts. Immutable audits and their actor remain for
// isolated database teardown; no deployment DB is permitted.
func TestClientUpdatePolicyPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if e := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); e != nil {
		t.Fatal(e)
	}
	store, e := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	ctx := context.Background()
	if e = db.Migrate(ctx, store); e != nil {
		t.Fatal(e)
	}
	s := New(store, audit.NewWriter(store), "")
	s.ceiling = func() (string, error) { return "2026.10.8.10", nil }
	original, e := s.Get(ctx)
	if e != nil {
		t.Fatal(e)
	}
	actor := "operator_" + uuid.NewString()
	if _, e = store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,$2,$3)`, actor, actor+"@example.test", "test-fixture-unused-password"); e != nil {
		t.Fatal(e)
	}
	defer func() {
		_, err := store.Pool().Exec(ctx, `UPDATE paperboat.client_update_policy SET revision=$1, minimum_version=$2, reason=$3, enforce_at=$4 WHERE component='pb'`, original.Revision, original.MinimumVersion, original.Reason, original.EnforceAt)
		if err != nil {
			t.Error(err)
		}
		_, err = store.Pool().Exec(ctx, `DELETE FROM paperboat.client_update_policy_requests WHERE actor_id=$1`, actor)
		if err != nil {
			t.Error(err)
		}
		// Immutable audit events and their operator actor remain until the
		// owning isolated test database is dropped by the test lead.

	}()
	input := Input{ExpectedRevision: original.Revision, MinimumVersion: "2026.10.8.2", Reason: "Support test"}
	created, e := s.Put(ctx, actor, "set-test-key", "test_reference", input)
	if e != nil {
		t.Fatal(e)
	}
	if created.Revision != original.Revision+1 {
		t.Fatal(created)
	}
	// Each component has its own floor: setting edge's leaves pb's alone, and pb's never reaches edge.
	edge := NewNode(store, audit.NewWriter(store), "", "edge")
	edge.ceiling = func() (string, error) { return "2026.10.8.10", nil }
	edgeBefore, e := edge.Get(ctx)
	if e != nil || edgeBefore.MinimumVersion == created.MinimumVersion {
		t.Fatalf("edge floor = %+v, %v", edgeBefore, e)
	}
	defer func() {
		if _, err := store.Pool().Exec(ctx, `UPDATE paperboat.client_update_policy SET revision=$1, minimum_version=$2, reason=$3, enforce_at=$4 WHERE component='edge'`, edgeBefore.Revision, edgeBefore.MinimumVersion, edgeBefore.Reason, edgeBefore.EnforceAt); err != nil {
			t.Error(err)
		}
	}()
	edgeSet, e := edge.Put(ctx, actor, "set-edge-key", "test_reference", Input{ExpectedRevision: edgeBefore.Revision, MinimumVersion: "2026.10.8.5", Reason: "edge test"})
	if e != nil || edgeSet.MinimumVersion != "2026.10.8.5" {
		t.Fatalf("edge put = %+v, %v", edgeSet, e)
	}
	if pb, e := New(store, nil, "").Get(ctx); e != nil || pb.MinimumVersion != created.MinimumVersion {
		t.Fatalf("pb floor after edge change = %+v, %v", pb, e)
	}

	// A committed write is immediately visible without querying. Concurrent
	// reads of a cold service coalesce into one read instead of a stampede.
	for _, tc := range []struct {
		name        string
		service     *Service
		wantQueries int64
	}{
		{"after_write", s, 0}, {"cold", New(store, nil, ""), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries atomic.Int64
			store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
				queries.Add(1)
				return ctx, func(string) {}
			})
			defer store.SetQueryObserver(nil)
			var readers sync.WaitGroup
			for range 64 {
				readers.Go(func() {
					got, err := tc.service.Get(ctx)
					if err != nil || got.Revision != created.Revision || got.MinimumVersion != created.MinimumVersion {
						t.Errorf("cached committed policy=%+v err=%v", got, err)
					}
				})
			}
			readers.Wait()
			if got := queries.Load(); got != tc.wantQueries {
				t.Fatalf("64 reads made %d queries, want %d", got, tc.wantQueries)
			}
		})
	}
	// A stale cache is served at once while one background read refreshes it: a database read that hangs
	// must not stall the gate (the first request after each refresh interval used to wait for it).
	t.Run("stale_cache_never_waits_for_the_database", func(t *testing.T) {
		release := make(chan struct{})
		var reads atomic.Int64
		store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
			reads.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return ctx, func(string) {}
		})
		defer store.SetQueryObserver(nil)
		s.cacheMu.Lock()
		s.checkedAt = time.Now().Add(-2 * PolicyRefreshInterval)
		s.cacheMu.Unlock()
		started := time.Now()
		for range 50 {
			got, err := s.Get(ctx)
			if err != nil || got.Revision != created.Revision {
				t.Fatalf("stale policy=%+v err=%v", got, err)
			}
		}
		if waited := time.Since(started); waited > time.Second {
			t.Fatalf("50 stale reads waited %v for a hung database read", waited)
		}
		close(release)
		deadline := time.Now().Add(5 * time.Second)
		for s.refreshing.Load() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := reads.Load(); got != 1 {
			t.Fatalf("50 stale reads started %d refreshes, want 1", got)
		}
		if _, fresh, _ := s.cachedPolicy(); !fresh {
			t.Fatal("the background refresh did not renew the cache")
		}
	})
	// Replay must survive a release-origin outage and preserve original revision.
	s.ceiling = func() (string, error) { return "", errors.New("origin down") }
	replay, e := s.Put(ctx, actor, "set-test-key", "test_reference", input)
	if e != nil || replay.Revision != created.Revision {
		t.Fatal(replay, e)
	}
	changed := input
	changed.Reason = "different intent"
	if _, e = s.Put(ctx, actor, "set-test-key", "test_reference", changed); !errors.Is(e, ErrIdempotency) {
		t.Fatalf("idempotency %v", e)
	}
	if _, e = s.Put(ctx, actor, "stale-test-key", "test_reference", input); !errors.Is(e, ErrConflict) {
		t.Fatalf("stale %v", e)
	}
	input.ExpectedRevision = created.Revision
	originFailure := errors.New("origin down")
	s.ceiling = func() (string, error) { return "", originFailure }
	if _, e = s.Put(ctx, actor, "unavailable-test-key", "test_reference", input); !errors.Is(e, ErrReleaseUnavailable) || !errors.Is(e, originFailure) || e.Error() != ErrReleaseUnavailable.Error() {
		t.Fatalf("unavailable failure lost safe cause: %v", e)
	}
	s.ceiling = func() (string, error) { return "2026.10.8.10", nil }
	input.MinimumVersion = "2026.10.8.11"
	if _, e = s.Put(ctx, actor, "future-test-key", "test_reference", input); !errors.Is(e, ErrFloorUnavailable) {
		t.Fatalf("future %v", e)
	}
	input.MinimumVersion = "2026.10.8.3"
	broken := New(store, nil, "")
	broken.ceiling = s.ceiling
	if _, e = broken.Put(ctx, actor, "audit-fail-test-key", "test_reference", input); e == nil {
		t.Fatal("audit failure accepted")
	}
	after, e := s.Get(ctx)
	if e != nil || after.Revision != created.Revision || after.MinimumVersion != created.MinimumVersion {
		t.Fatalf("atomicity %+v %v", after, e)
	}
	// Two writers with the same expected revision cannot both commit.
	results := make(chan error, 2)
	for _, key := range []string{"race-policy-key-a", "race-policy-key-b"} {
		go func(key string) { _, err := s.Put(ctx, actor, key, "test_reference", input); results <- err }(key)
	}
	winners, conflicts := 0, 0
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			winners++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("concurrent results winners=%d conflicts=%d", winners, conflicts)
	}
	s.ceiling = func() (string, error) { return "", errors.New("origin down") }
	cleared, e := s.Put(ctx, actor, "clear-test-key", "test_reference", Input{ExpectedRevision: created.Revision + 1})
	if e != nil || cleared.MinimumVersion != "" {
		t.Fatal(cleared, e)
	}
	// Retrying an old successful write returns its original receipt, but must
	// not resurrect that floor in the gate after a newer clear committed.
	old, err := s.Put(ctx, actor, "set-test-key", "test_reference", Input{ExpectedRevision: original.Revision, MinimumVersion: "2026.10.8.2", Reason: "Support test"})
	if err != nil || old.Revision != created.Revision {
		t.Fatalf("old receipt=%+v err=%v", old, err)
	}
	latest, err := s.Get(ctx)
	if err != nil || latest.Revision != cleared.Revision || latest.MinimumVersion != "" {
		t.Fatalf("old replay rolled gate back: %+v err=%v", latest, err)
	}
	var count int
	if e = store.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type='oldest_version.changed'`, actor).Scan(&count); e != nil || count != 4 { // 3 pb changes + 1 edge
		t.Fatalf("audit count %d %v", count, e)
	}
}

// A server release brings its own minimum at its first start, with time to update; an operator's higher one stays, and nobody
// goes below the server's own.
func TestTheServersOwnMinimumPostgres(t *testing.T) {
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
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	original, err := New(store, nil, "").Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set := func(minimum string, enforceAt *time.Time) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, `UPDATE paperboat.client_update_policy SET minimum_version=$1, enforce_at=$2 WHERE component='pb'`, minimum, enforceAt); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		if _, err := store.Pool().Exec(ctx, `UPDATE paperboat.client_update_policy SET revision=$1, minimum_version=$2, reason=$3, enforce_at=$4 WHERE component='pb'`, original.Revision, original.MinimumVersion, original.Reason, original.EnforceAt); err != nil {
			t.Error(err)
		}
	}()
	policy := func(version string) Policy {
		t.Helper()
		service := New(store, nil, version)
		if err := service.RaiseToOldest(ctx); err != nil {
			t.Fatal(err)
		}
		p, err := service.Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	const own, higher = "2027.12.30.1", "2027.12.29.1"
	set("", nil)
	if p := policy("development"); p.MinimumVersion != "" || p.ServerVersion != "" {
		t.Fatalf("a test build set %+v", p)
	}
	raised := policy(own)
	if raised.MinimumVersion != OldestPB || raised.EnforceAt == nil || !raised.EnforceAt.After(time.Now()) || raised.ServerVersion != own {
		t.Fatalf("first start = %+v", raised)
	}
	if again := policy(own); again.Revision != raised.Revision {
		t.Fatalf("raised twice: %+v", again)
	}
	set(higher, nil)
	if p := policy(own); p.MinimumVersion != higher {
		t.Fatalf("an operator's minimum was lowered to %q", p.MinimumVersion)
	}
	for _, minimum := range []string{"", "2026.01.01.1"} {
		in := Input{ExpectedRevision: policy(own).Revision, MinimumVersion: minimum}
		if minimum != "" {
			in.Reason = "test"
		}
		if _, err := New(store, nil, own).Put(ctx, "nobody", uuid.NewString(), "test_reference", in); !errors.Is(err, ErrBelowOldest) {
			t.Fatalf("minimum %q: %v", minimum, err)
		}
	}
}
