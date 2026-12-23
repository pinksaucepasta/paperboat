package db

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
)

// LockTeamWrites serializes team-touching writes (membership, grants, policy, access sessions). It must be
// the first statement of the transaction: LOCK TABLE takes no snapshot, so a SERIALIZABLE transaction's
// snapshot is taken after the lock is granted and sees every write of the transaction it waited for.
// (An advisory lock taken by a SELECT took the snapshot before waiting, and waiters failed with 40001.)
func LockTeamWrites(ctx context.Context, tx *Tx) error {
	_, err := tx.Exec(ctx, `LOCK TABLE paperboat.team_write_fence IN EXCLUSIVE MODE`)
	return err
}

// TeamWriteFenceBuckets is how many lock buckets team writes spread over (migration 192).
const TeamWriteFenceBuckets = 16

// TeamWriteFenceBucket is the bucket a team's writes lock.
func TeamWriteFenceBucket(team string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(team))
	return int(h.Sum32() % TeamWriteFenceBuckets)
}

// LockTeamWritesFor serializes writes that touch only this team: they wait for the global lock and for
// writes of teams in the same bucket, not for other teams. It must be the first statement of the
// transaction, like LockTeamWrites. A transaction that later needs the global lock may deadlock with
// another one doing the same; PostgreSQL ends one (40P01) and InTx retries it.
func LockTeamWritesFor(ctx context.Context, tx *Tx, team string) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE paperboat.team_write_fence IN ROW SHARE MODE`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`LOCK TABLE paperboat.team_write_fence_%02d IN EXCLUSIVE MODE`, TeamWriteFenceBucket(team)))
	return err
}

// LockTeamReads orders a transaction that reads any team's state (membership, policy, grants) and writes only rows of its
// own (a terminal, an access session) against every team's writers, but not against other such readers: with the global
// lock instead, one terminal opened at a time in the whole product. It must be the first statement of the transaction.
func LockTeamReads(ctx context.Context, tx *Tx) error {
	_, err := tx.Exec(ctx, lockTeamReads)
	return err
}

var lockTeamReads = func() string {
	tables := []string{"paperboat.team_write_fence"}
	for bucket := range TeamWriteFenceBuckets {
		tables = append(tables, fmt.Sprintf("paperboat.team_write_fence_%02d", bucket))
	}
	return `LOCK TABLE ` + strings.Join(tables, ", ") + ` IN ROW SHARE MODE`
}()

// LockTeamReadsFor orders a transaction that reads this team's state (membership, policy) and writes only rows
// of its own against the team's writers, but not against other such readers of any team: ROW SHARE conflicts
// only with the global lock and the team's bucket writers. It must be the first statement of the transaction.
func LockTeamReadsFor(ctx context.Context, tx *Tx, team string) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`LOCK TABLE paperboat.team_write_fence, paperboat.team_write_fence_%02d IN ROW SHARE MODE`, TeamWriteFenceBucket(team)))
	return err
}

// LockTeamsFor orders a transaction against several teams at once: ROW SHARE on the global fence, then each team's
// bucket in bucket order (EXCLUSIVE to write, ROW SHARE to read), so two such transactions never deadlock on the
// buckets. Like LockTeamWritesFor it must come before the transaction's first snapshot.
func LockTeamsFor(ctx context.Context, tx *Tx, write bool, teams ...string) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE paperboat.team_write_fence IN ROW SHARE MODE`); err != nil {
		return err
	}
	teams = slices.Clone(teams)
	slices.SortFunc(teams, func(a, b string) int {
		return cmp.Or(cmp.Compare(TeamWriteFenceBucket(a), TeamWriteFenceBucket(b)), cmp.Compare(a, b))
	})
	mode := "ROW SHARE"
	if write {
		mode = "EXCLUSIVE"
	}
	for _, team := range teams {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`LOCK TABLE paperboat.team_write_fence_%02d IN %s MODE`, TeamWriteFenceBucket(team), mode)); err != nil {
			return err
		}
	}
	return nil
}
