package announcements

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The admin panel's bell. Its notices are rows of the audience 'admin', which nothing else reads. What is read is kept
// for each operator, for notices and for problems alike: also an operator who is no account has a bell.

// MaxBellMarks bounds what one operator has marked as read.
const MaxBellMarks = 500

// AdminNoticeTx puts one notice in the admin panel's bell of one operator, in the caller's transaction.
func AdminNoticeTx(ctx context.Context, tx *db.Tx, operatorID, title, body, link string) error {
	id := "ann_" + uuid.NewString()
	_, err := tx.Exec(ctx, `INSERT INTO paperboat.announcements(id,kind,title,body,link_url,severity,audience_kind,audience_value,starts_at,created_by,idempotency_key)
 VALUES($1,'notice',$2,$3,$4,'warning','admin',$5,now(),$6,$1)`, id, title, body, link, operatorID, SystemCreator)
	return err
}

// BellMark says up to which start and level one entry of the bell was read.
type BellMark struct {
	Key   string    `json:"key"`
	Since time.Time `json:"since"`
	Level string    `json:"level"`
}

// Bell is the operator's own notices and everything they marked as read.
type Bell struct {
	Notices []Notice   `json:"notices"`
	Read    []BellMark `json:"read"`
}

// AdminBell is the operator's part of the bell; whether a notice is read is in Read, like for a problem.
func (s *Service) AdminBell(ctx context.Context, operatorID string) (Bell, error) {
	rows, err := s.store.Pool().Query(ctx, `SELECT a.id,a.title,a.body,coalesce(a.link_url,''),a.starts_at,false FROM paperboat.announcements a
 WHERE a.kind='notice' AND a.audience_kind='admin' AND a.audience_value=$1 AND `+live+` ORDER BY a.starts_at DESC, a.seq DESC LIMIT $2`, operatorID, MaxNotices)
	if err != nil {
		return Bell{}, fmt.Errorf("read the notices: %w", err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Notice])
	if err != nil {
		return Bell{}, fmt.Errorf("read the notices: %w", err)
	}
	rows, err = s.store.Pool().Query(ctx, `SELECT key,since,level FROM paperboat.operator_bell_reads WHERE operator_id=$1 LIMIT $2`, operatorID, MaxBellMarks)
	if err != nil {
		return Bell{}, fmt.Errorf("read what was read: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[BellMark])
	if err != nil {
		return Bell{}, fmt.Errorf("read what was read: %w", err)
	}
	return Bell{Notices: append([]Notice{}, notices...), Read: append([]BellMark{}, read...)}, nil
}

// MarkAdminBell keeps the marks. complete says that marks is every entry of the bell that is read: the rest belongs to
// problems that are gone, and is removed.
func (s *Service) MarkAdminBell(ctx context.Context, operatorID string, marks []BellMark, complete bool) error {
	if len(marks) > MaxBellMarks {
		return fmt.Errorf("%w: mark at most %d entries", ErrInvalid, MaxBellMarks)
	}
	keys, sinces, levels := []string{}, []time.Time{}, []string{}
	seen := map[string]bool{}
	for _, m := range marks {
		if m.Key == "" || !utf8.ValidString(m.Key) || utf8.RuneCountInString(m.Key) > 512 || m.Since.IsZero() ||
			m.Level != "now" && m.Level != "today" && m.Level != "later" {
			return fmt.Errorf("%w: a mark names the entry, its start and its level", ErrInvalid)
		}
		if !seen[m.Key] {
			seen[m.Key] = true
			keys, sinces, levels = append(keys, m.Key), append(sinces, m.Since), append(levels, m.Level)
		}
	}
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if complete {
			if _, err := tx.Exec(ctx, `DELETE FROM paperboat.operator_bell_reads WHERE operator_id=$1 AND NOT key=ANY($2)`, operatorID, keys); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO paperboat.operator_bell_reads(operator_id,key,since,level)
 SELECT $1,k,s,l FROM unnest($2::text[],$3::timestamptz[],$4::text[]) AS m(k,s,l)
 ON CONFLICT (operator_id,key) DO UPDATE SET since=excluded.since,level=excluded.level`, operatorID, keys, sinces, levels)
		if err != nil || complete {
			return err
		}
		// Kept marks and new ones together stay within the bound; the oldest others go.
		_, err = tx.Exec(ctx, `DELETE FROM paperboat.operator_bell_reads WHERE operator_id=$1 AND key IN (SELECT key FROM paperboat.operator_bell_reads
 WHERE operator_id=$1 AND NOT key=ANY($2) ORDER BY since DESC, key OFFSET $3)`, operatorID, keys, MaxBellMarks-len(keys))
		return err
	})
}
