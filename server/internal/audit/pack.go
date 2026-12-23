package audit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

const (
	// PackAfter is how long an event stays a row. A host uploads the events of an offline week and is answered from the
	// rows which of them are known (usermachines.OfflineAuditRetention, 7 days), so it is a day more than that.
	PackAfter = 8 * 24 * time.Hour
	// packSpan is how much older a workspace's oldest row gets before events that fill no chunk are packed: a chunk of
	// a quiet workspace holds a week instead of a handful of events.
	packSpan = 7 * 24 * time.Hour
	// ChunkEvents bounds one chunk. Beyond a thousand events it gets hardly smaller, only slower to open for one page.
	ChunkEvents = 1000
)

// lookups are event types the server itself looks for as long as they are kept: a computer that was replaced
// (usermachines.replaceMachineTx) or removed (usermachines.RemovedBy), a removed self-hosted node (retention), and
// reduced traffic, which every later usage report of the month tries to write again (billing). They are rare and stay
// rows.
var lookups = []string{"user_machine.replaced", "user_machine.final_deleted", "selfhost.installation_removed", "billing.bandwidth_throttled"}

// Pack moves the packable events of the workspace with the oldest ones from audit_events into audit_chunks and reports how
// many; 0 means there is nothing to do or another server is packing. Each chunk is one transaction, so a server that
// dies leaves every event in exactly one place.
func Pack(ctx context.Context, store *db.DB) (packed int64, err error) {
	var workspace string
	err = store.SQL().QueryRowContext(ctx, `SELECT coalesce(activity_workspace_id,'') FROM paperboat.audit_events
 WHERE created_at<now()-make_interval(secs=>$1) AND event_type<>ALL($2::text[]) ORDER BY created_at LIMIT 1`, (PackAfter + packSpan).Seconds(), lookups).Scan(&workspace)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	for err == nil {
		var n int
		n, err = packChunk(ctx, store, workspace)
		packed += int64(n)
		if n < ChunkEvents {
			break
		}
	}
	return packed, err
}

// packChunk packs the oldest events of workspace: a full chunk, or fewer once the oldest has waited packSpan.
func packChunk(ctx context.Context, store *db.DB, workspace string) (packed int, err error) {
	in := `activity_workspace_id=$1`
	if workspace == "" {
		in = `activity_workspace_id IS NULL AND $1=''`
	}
	err = store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		packed = 0
		var alone bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('audit_pack',0))`).Scan(&alone); err != nil || !alone {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('paperboat.audit_pack','on',true)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+rowColumns+` FROM audit_events WHERE `+in+` AND created_at<now()-make_interval(secs=>$2)
 AND event_type<>ALL($3::text[]) ORDER BY cursor_sequence LIMIT $4 FOR UPDATE`, workspace, PackAfter.Seconds(), lookups, ChunkEvents)
		if err != nil {
			return err
		}
		events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Row, error) { return scanRow(row) })
		if err != nil {
			return err
		}
		waited := slices.ContainsFunc(events, func(e Row) bool { return time.Since(e.CreatedAt) > PackAfter+packSpan })
		if len(events) < ChunkEvents && !waited {
			return nil
		}
		data, err := encodeChunk(events)
		if err != nil {
			return err
		}
		// The rows go now: read the chunk back first.
		if back, err := decodeChunk(data, nil); err != nil || !slices.EqualFunc(back, events, sameRow) {
			return errors.Join(errors.New("audit chunk does not read back"), err)
		}
		first, last := span(events)
		if _, err := tx.Exec(ctx, `INSERT INTO audit_chunks(workspace_id,first_sequence,last_sequence,first_at,last_at,event_count,terms,events) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
			workspace, events[0].Sequence, events[len(events)-1].Sequence, first, last, len(events), terms(events), data); err != nil {
			return err
		}
		sequences := make([]int64, len(events))
		for i, e := range events {
			sequences[i] = e.Sequence
		}
		tag, err := tx.Exec(ctx, `DELETE FROM audit_events WHERE cursor_sequence=ANY($1::bigint[])`, sequences)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(events)) {
			return fmt.Errorf("audit pack deleted %d of %d rows", tag.RowsAffected(), len(events))
		}
		packed = len(events)
		return nil
	})
	return packed, err
}

func sameRow(a, b Row) bool {
	same := a.CreatedAt.Equal(b.CreatedAt)
	a.CreatedAt = b.CreatedAt
	return same && a == b
}

// span is the time range of events: they are in sequence order, which is only nearly the order of their times.
func span(events []Row) (first, last time.Time) {
	first, last = events[0].CreatedAt, events[0].CreatedAt
	for _, e := range events {
		if e.CreatedAt.Before(first) {
			first = e.CreatedAt
		}
		if e.CreatedAt.After(last) {
			last = e.CreatedAt
		}
	}
	return first, last
}

// RewriteChunksTx passes every event of the chunks that where selects through edit, which may change it or drop it by
// returning false, and stores what is left. It returns the ids of the chunks where selected. The database allows it to
// retention and account deletion only, each under its own setting (reject_audit_chunk_mutation).
func RewriteChunksTx(ctx context.Context, tx *db.Tx, edit func(*Row) bool, where string, args ...any) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM audit_chunks WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		var data []byte
		err := tx.QueryRow(ctx, `SELECT events FROM audit_chunks WHERE id=$1 FOR UPDATE`, id).Scan(&data)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // expired meanwhile
		}
		if err != nil {
			return nil, err
		}
		events, err := decodeChunk(data, nil)
		if err != nil {
			return nil, fmt.Errorf("audit chunk %d: %w", id, err)
		}
		kept := events[:0]
		for _, e := range events {
			if edit(&e) {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			return nil, fmt.Errorf("audit chunk %d: an edit may not drop every event", id)
		}
		if data, err = encodeChunk(kept); err != nil {
			return nil, err
		}
		first, last := span(kept)
		if _, err := tx.Exec(ctx, `UPDATE audit_chunks SET first_sequence=$2,last_sequence=$3,first_at=$4,last_at=$5,event_count=$6,terms=$7,events=$8 WHERE id=$1`,
			id, kept[0].Sequence, kept[len(kept)-1].Sequence, first, last, len(kept), terms(kept), data); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// DeletedActorJob is the account deletion job that calls ForgetActorTx until it is done. While it is queued, Read shows
// the events of its account as ForgetActorTx leaves them.
const DeletedActorJob = "audit_chunks"

// ForgetActorTx clears userID as the actor of the events in the next few chunks after the chunk id after, and returns
// the last id it reached; done says there are no more. No chunk can start to name an account whose rows are cleared.
func ForgetActorTx(ctx context.Context, tx *db.Tx, userID string, after int64) (reached int64, done bool, err error) {
	const chunks = 8
	if _, err := tx.Exec(ctx, `SELECT set_config('paperboat.audit_anonymize','on',true)`); err != nil {
		return after, false, err
	}
	ids, err := RewriteChunksTx(ctx, tx, func(e *Row) bool {
		if e.ActorUserID == userID {
			e.forgetActor()
		}
		return true
	}, `terms && ARRAY[$1::int] AND id>$2 ORDER BY id LIMIT $3`, Term(TermActor, userID), after, chunks)
	if err != nil || len(ids) == 0 {
		return after, err == nil, err
	}
	return ids[len(ids)-1], len(ids) < chunks, nil
}

// forgetActor leaves of the actor what account deletion leaves in a row (accountdeletion.anonymizeAuditTx).
func (e *Row) forgetActor() {
	if e.AccountID == e.ActorUserID {
		e.AccountID = ""
	}
	e.ActorType, e.ActorUserID, e.ActorEmail, e.ActorID = "deleted_user", "", "", ""
}
