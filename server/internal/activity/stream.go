package activity

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Since returns up to limit events of one workspace after the cursor sequence, oldest first, for
// streaming to a SIEM (PLAN F19-10). Events newer than settle are left for a later read: a
// transaction can commit an event after one with a higher sequence, and a stream cursor must
// never pass an event that is not visible yet.
func (s *Service) Since(ctx context.Context, ws string, after int64, limit int, settle time.Duration) ([]Event, error) {
	var out []Event
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction starts from the state before the first attempt.
		out = nil
		r := audit.Read{Above: after, OldestFirst: true}
		r.InWorkspace(ws)
		// The database's clock wrote created_at; packed events settled long ago.
		r.Filter(`created_at<now()-make_interval(secs=>?)`, settle.Seconds(), func(*audit.Head) bool { return true })
		events, err := r.PageTx(ctx, tx, limit)
		if err != nil {
			return err
		}
		for _, e := range events {
			out = append(out, view(e, ws))
		}
		return NameUsersTx(ctx, tx, out)
	})
	return out, err
}

// Sequence is the event's position in the audit log, used as a stream cursor.
func (e Event) Sequence() int64 { return e.sequence }

// Latest is the current end of the audit log; a new stream starts there.
func (s *Service) Latest(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.SQL().QueryRowContext(ctx, `SELECT greatest(0,(SELECT max(cursor_sequence) FROM paperboat.audit_events),(SELECT max(last_sequence) FROM paperboat.audit_chunks))`).Scan(&n)
	return n, err
}
