package credentials

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
)

// Anybody who knows an address can enter wrong passwords for it, so at a sign-in they lock the network they come from, not the
// account: its owner still gets in from elsewhere. Only maxGuesses in an hour, from many networks, lock the password itself.
// Wrong codes go to Fail, for they need the password first; the two locks are apart, so that a new password ends only this one.
// Prior art: better-auth packages/core/src/utils/ip.ts (limits per address).
const maxGuesses = 100

// guesses names the holder's rows in auth_rate_limits: one per network, one for all of them, and the lock.
func (k Kind) guesses(holder, which string) string {
	return "wrong-password:" + k.accounts + ":" + holder + ":" + which
}

func network(ctx context.Context) string { return "from:" + addrlimit.Key(audit.ClientFrom(ctx).IP) }

// RefuseGuess answers ErrLocked for a password of somebody who is not signed in while one of the locks holds.
func (k Kind) RefuseGuess(ctx context.Context, tx *db.Tx, holder string) error {
	if err := k.RefuseLocked(ctx, tx, holder); err != nil {
		return err
	}
	var locked bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM auth_rate_limits WHERE window_start>$1 AND (bucket_key=$2 AND request_count>=$3 OR bucket_key=$4))`,
		time.Now(), k.guesses(holder, network(ctx)), MaxFailures, k.guesses(holder, "lock")).Scan(&locked)
	if err == nil && locked {
		err = ErrLocked
	}
	return err
}

// FailGuess counts a wrong password of somebody who is not signed in. locked: this was the last one for now.
func (k Kind) FailGuess(ctx context.Context, tx *db.Tx, holder string) (locked bool, err error) {
	now := time.Now().UTC()
	// A row is named by the end of its window: every other counter in the table deletes rows older than a minute.
	count := func(which string, until time.Time) (int32, error) {
		return tx.Queries().TakeAuthRateLimit(ctx, dbsqlc.TakeAuthRateLimitParams{BucketKey: k.guesses(holder, which), RateWindow: until, Cutoff: now.Add(-time.Minute)})
	}
	here, err := count(network(ctx), now.Truncate(Lockout).Add(Lockout))
	if err != nil {
		return false, err
	}
	all, err := count("all", now.Truncate(time.Hour).Add(time.Hour))
	if err != nil {
		return false, err
	}
	if all >= maxGuesses {
		_, err = count("lock", now.Add(Lockout))
		return true, err
	}
	return here >= MaxFailures, nil
}

// forgetGuesses ends the count and the lock of wrong passwords, whatever network they came from.
func (k Kind) forgetGuesses(ctx context.Context, tx *db.Tx, holder string) error {
	_, err := tx.Exec(ctx, `DELETE FROM auth_rate_limits WHERE starts_with(bucket_key,$1)`, k.guesses(holder, ""))
	return err
}
