// Package productusage counts how the product is used in the server's own database, for the admin panel's Analytics page
// without PostHog: one row per person, UTC day and feature, with the hours of the day it was used in (product_usage_days). It
// takes what a machine or the console reports (Recorder) and what the audit log says (Follow). It keeps no events, addresses,
// pages or names.
package productusage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Features beside the ones the page lists (posthogquery.AdoptionFeatures).
const (
	Console = "console" // had the console open
	active  = "active"  // did anything; written with every other feature
	machine = "machine" // added a machine
	paid    = "paid"    // became a paying customer
)

const (
	// Every is how often the counters are written.
	Every        = 30 * time.Second
	writeTimeout = 10 * time.Second
	batchRows    = 1000
	// maxPending bounds what waits while the database cannot be written; more is dropped.
	maxPending = 200_000
)

// use is that account used feature in one hour since 1970.
type use struct {
	account, feature string
	hour             int64
}

func useAt(account, feature string, at time.Time) use { return use{account, feature, at.Unix() / 3600} }

// Recorder collects uses in memory, so that no request waits for them. Its methods do nothing on nil.
type Recorder struct {
	store   *db.DB
	now     func() time.Time
	mu      sync.Mutex
	pending map[use]time.Time
	hour    int64
	written map[use]bool // in this hour: the same use every minute is one write
	off     bool         // the page's numbers come from PostHog
}

func NewRecorder(store *db.DB) *Recorder {
	return &Recorder{store: store, now: time.Now, pending: map[use]time.Time{}, written: map[use]bool{}}
}

// Mark notes that account uses feature now.
func (r *Recorder) Mark(account, feature string) {
	if r == nil || account == "" {
		return
	}
	at := r.now()
	u := useAt(account, feature, at)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.off {
		return
	}
	if u.hour > r.hour {
		r.hour = u.hour
		clear(r.written)
	}
	// The console's row also says who is here now, so it is written again.
	last, waits := r.pending[u]
	if feature != Console && r.written[u] || !waits && len(r.pending) >= maxPending {
		return
	}
	if at.After(last) {
		r.pending[u] = at
	}
}

// Count writes what was noted and counts the audit log while own says that the page shows these counters. Otherwise nothing is
// noted or written; the first call after that goes on in the audit log where the last one stopped.
func (r *Recorder) Count(ctx context.Context, keep time.Duration, own func(context.Context) (bool, error)) error {
	on, err := own(ctx)
	if err != nil {
		return fmt.Errorf("read where the Analytics page's numbers come from: %w", err)
	}
	r.mu.Lock()
	if r.off = !on; r.off {
		clear(r.pending)
	}
	r.mu.Unlock()
	if !on {
		return nil
	}
	return errors.Join(r.Flush(ctx), Follow(ctx, r.store, keep))
}

// Flush writes what was noted; what cannot be written waits for the next time.
func (r *Recorder) Flush(ctx context.Context) error {
	r.mu.Lock()
	batch := r.pending
	r.pending = map[use]time.Time{}
	r.mu.Unlock()
	err := write(ctx, r.store, batch)
	r.mu.Lock()
	defer r.mu.Unlock()
	for u, at := range batch {
		switch {
		case err == nil && u.hour == r.hour:
			r.written[u] = true
		case err != nil && len(r.pending) < maxPending && at.After(r.pending[u]):
			r.pending[u] = at
		}
	}
	return err
}

// FlushLast is Flush for a server that stops, while own says that the page shows these counters.
func (r *Recorder) FlushLast(ctx context.Context, own func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if on, err := own(ctx); err != nil || !on {
		return err
	}
	return r.Flush(ctx)
}

// An account "team:<id>" stands for the team's owner. A deleted account is not counted. Sorted, so that two servers never wait
// for each other's rows. The lock keeps an account from being deleted between the look at it and the write.
const upsert = `WITH v AS MATERIALIZED (
SELECT u.id,v.feature,v.at FROM unnest($1::text[],$2::text[],$3::timestamptz[]) AS v(account,feature,at)
JOIN paperboat.users u ON u.id=CASE WHEN v.account LIKE 'team:%' THEN (SELECT owner_account FROM paperboat.teams WHERE team_id=substr(v.account,6)) ELSE v.account END
WHERE u.status<>'deleted' ORDER BY u.id FOR SHARE OF u)
INSERT INTO paperboat.product_usage_days AS d(feature,day,account_id,hours,seen_at)
SELECT f.feature,(v.at AT TIME ZONE 'UTC')::date,v.id,bit_or(1<<extract(hour FROM v.at AT TIME ZONE 'UTC')::int),max(v.at)
FROM v CROSS JOIN LATERAL (VALUES (v.feature),('` + active + `')) AS f(feature)
GROUP BY 1,2,3 ORDER BY 1,2,3
ON CONFLICT (feature,day,account_id) DO UPDATE SET hours=d.hours|excluded.hours,seen_at=greatest(d.seen_at,excluded.seen_at)
WHERE d.hours|excluded.hours<>d.hours OR d.feature='` + Console + `' AND excluded.seen_at>d.seen_at`

// write stores uses. Storing one again changes nothing.
func write(ctx context.Context, store *db.DB, uses map[use]time.Time) error {
	keys := slices.SortedFunc(maps.Keys(uses), func(a, b use) int {
		return cmp.Or(cmp.Compare(a.feature, b.feature), cmp.Compare(a.hour, b.hour), cmp.Compare(a.account, b.account))
	})
	for part := range slices.Chunk(keys, batchRows) {
		accounts, features, times := make([]string, len(part)), make([]string, len(part)), make([]time.Time, len(part))
		for i, u := range part {
			accounts[i], features[i], times[i] = u.account, u.feature, uses[u]
		}
		bounded, cancel := context.WithTimeout(ctx, writeTimeout)
		_, err := store.Pool().Exec(bounded, upsert, accounts, features, times)
		cancel()
		if err != nil {
			return errors.Join(errors.New("write the usage counters"), err)
		}
	}
	return nil
}
