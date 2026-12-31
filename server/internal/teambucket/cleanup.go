package teambucket

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// The bounds of one ClearRemoved pass; what is left waits for the next.
const (
	cleanupFolders = 20
	cleanupObjects = 1000
	// A folder is emptied only once every upload link signed before its rows went has expired, so none refills it.
	cleanupDelay = shared.URLLifetime + time.Minute
	// drainTime is how long an admin waits at most for Drain.
	drainTime = 15 * time.Second
)

// serverFolder is all that may ever be cleared: a workspace's folder of the server's storage, or one recording's or
// waiting send's inside it (migration 933 checks the same).
var serverFolder = regexp.MustCompile(`^workspaces/[0-9a-f]{64}/(v1/(recordings|files)/[^/]+/)?$`)

// ClearRemoved deletes, from the server's own storage and never from a workspace's bucket, the folders noted when the
// rows naming their objects were removed. A folder keeps its note until a listing shows it empty.
func (s *Service) ClearRemoved(ctx context.Context) error {
	if !s.noPlans {
		// A server with plans never writes to its own storage, so there is nothing behind the notes.
		return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM storage_cleanup`)
			return err
		})
	}
	if s.own == nil {
		return nil
	}
	place, err := s.own.Current(ctx, s.db.Pool())
	if err != nil || place == nil {
		return err // without a storage the notes wait until the server has one again
	}
	store, err := OpenServer(ctx, *place, s.own.Client(*place), "")
	if err != nil {
		return err
	}
	_, err = clearNotes(ctx, s.db, store, s.now().Add(-cleanupDelay))
	return err
}

// QueueEnded notes the folders of waiting files that ended and are still in the server's storage, as if their rows were gone.
func QueueEnded(ctx context.Context, tx *db.Tx) error {
	_, err := tx.Exec(ctx, `WITH ended AS (UPDATE team_inbox_requests SET stored_deleted_at=now()
 WHERE stored_prefix IS NOT NULL AND stored_prefix||'/'=paperboat.workspace_folder(team_id) AND stored_deleted_at IS NULL AND held_machine_id IS NULL
 AND (status IN('declined','expired','revoked','completed') OR expires_at<=now()) RETURNING stored_prefix||'/v1/files/'||request_id||'/' AS folder)
 SELECT paperboat.queue_storage_cleanup(folder) FROM ended`)
	return err
}

// Drain carries out in store every deletion that waits, before the server goes to another storage: nothing looks here again. It
// does not wait for upload links to expire. A folder it could not empty keeps its note.
func Drain(ctx context.Context, database *db.DB, store *Store) error {
	ctx, cancel := context.WithTimeout(ctx, drainTime)
	defer cancel()
	if err := database.InTx(ctx, QueueEnded); err != nil {
		return err
	}
	for {
		if n, err := clearNotes(ctx, database, store, time.Now()); err != nil || n == 0 {
			return err
		}
	}
}

// clearNotes empties the folders noted until due, a bounded batch, and reports how many it looked at.
func clearNotes(ctx context.Context, database *db.DB, store *Store, due time.Time) (int, error) {
	type note struct {
		prefix string
		queued time.Time
	}
	var notes []note
	err := database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		notes = nil // a replayed transaction starts over
		rows, err := tx.Query(ctx, `SELECT prefix, queued_at FROM storage_cleanup WHERE queued_at <= $1 ORDER BY queued_at LIMIT $2`, due, cleanupFolders)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n note
			if err := rows.Scan(&n.prefix, &n.queued); err != nil {
				return err
			}
			notes = append(notes, n)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	budget := cleanupObjects
	for _, n := range notes {
		if budget == 0 {
			break
		}
		if !serverFolder.MatchString(n.prefix) {
			return 0, fmt.Errorf("refusing to clear %q: not a workspace folder", n.prefix)
		}
		empty, deleted, err := store.clear(ctx, n.prefix, budget)
		budget -= deleted
		if err != nil {
			return 0, fmt.Errorf("clear %s: %w", n.prefix, err)
		}
		// Not empty yet: the note goes to the back of the line, so one large folder never starves the others.
		query := `UPDATE storage_cleanup SET queued_at = $3 WHERE prefix = $1 AND queued_at = $2`
		args := []any{n.prefix, n.queued, due}
		if empty {
			query, args = `DELETE FROM storage_cleanup WHERE prefix = $1 AND queued_at = $2`, args[:2]
		}
		if err := database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(notes), nil
}

// clear deletes up to limit objects below prefix and reports whether none is left.
func (s *Store) clear(ctx context.Context, prefix string, limit int) (bool, int, error) {
	page, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(s.cfg.Bucket), Prefix: aws.String(prefix), MaxKeys: aws.Int32(int32(limit))})
	if err != nil {
		return false, 0, err
	}
	for i, object := range page.Contents {
		key := aws.ToString(object.Key)
		if len(key) <= len(prefix) || key[:len(prefix)] != prefix {
			return false, i, errors.New("the storage listed an object outside the folder asked for")
		}
		if err := s.Delete(ctx, key); err != nil {
			return false, i, err
		}
	}
	return !aws.ToBool(page.IsTruncated), len(page.Contents), nil
}
