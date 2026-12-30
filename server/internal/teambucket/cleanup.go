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
	type note struct {
		prefix string
		queued time.Time
	}
	var notes []note
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		notes = nil // a replayed transaction starts over
		rows, err := tx.Query(ctx, `SELECT prefix, queued_at FROM storage_cleanup WHERE queued_at <= $1 ORDER BY queued_at LIMIT $2`, s.now().Add(-cleanupDelay), cleanupFolders)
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
	if err != nil || len(notes) == 0 {
		return err
	}
	store, err := OpenServer(ctx, *place, s.own.Client(*place), "")
	if err != nil {
		return err
	}
	budget := cleanupObjects
	for _, n := range notes {
		if budget == 0 {
			break
		}
		if !serverFolder.MatchString(n.prefix) {
			return fmt.Errorf("refusing to clear %q: not a workspace folder", n.prefix)
		}
		empty, deleted, err := store.clear(ctx, n.prefix, budget)
		budget -= deleted
		if err != nil {
			return fmt.Errorf("clear %s: %w", n.prefix, err)
		}
		// Not empty yet: the note goes to the back of the line, so one large folder never starves the others.
		query := `UPDATE storage_cleanup SET queued_at = $3 WHERE prefix = $1 AND queued_at = $2`
		args := []any{n.prefix, n.queued, s.now().Add(-cleanupDelay)}
		if empty {
			query, args = `DELETE FROM storage_cleanup WHERE prefix = $1 AND queued_at = $2`, args[:2]
		}
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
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
