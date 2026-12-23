package recordings

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// ErrNoBucket means the workspace has nowhere to keep recordings.
var ErrNoBucket = errors.New("there is no bucket for recordings")

// ErrPersonal means the recording is personal and this server has plans: it stays on its machine and never has a bucket.
var ErrPersonal = errors.New("a personal recording is not copied to a bucket")

// ErrNotArchived means no segment of the recording is in the bucket.
var ErrNotArchived = errors.New("the recording is not archived in the team bucket")

// Buckets opens where a workspace keeps its files inside the caller's transaction (teambucket.Service). DefaultStorage
// reports that every workspace has a place.
type Buckets interface {
	StoreFor(ctx context.Context, tx *db.Tx, scope string) (teambucket.ObjectStore, error)
	DefaultStorage() bool
}

// SetBuckets connects the service to the team buckets; without it the archive endpoints answer ErrNoBucket.
func (s *Service) SetBuckets(b Buckets) { s.buckets = b }

func (s *Service) storeTx(ctx context.Context, tx *db.Tx, team string) (teambucket.ObjectStore, error) {
	if s.buckets == nil {
		if isPersonalScope(team) {
			return nil, ErrPersonal
		}
		return nil, ErrNoBucket
	}
	store, err := s.buckets.StoreFor(ctx, tx, team)
	if errors.Is(err, teambucket.ErrPersonal) {
		return nil, ErrPersonal
	}
	if errors.Is(err, teambucket.ErrNotFound) {
		return nil, ErrNoBucket
	}
	return store, err
}

// UploadURLs is POST /v1/machine/recordings/{id}/upload-urls: one presigned upload per closed segment the machine
// names, bound to its size and SHA-256, for the machine that owns the recording only.
func (s *Service) UploadURLs(ctx context.Context, machineID, id string, in shared.UploadRequest) (shared.UploadURLs, error) {
	if !recording.ValidRecordingID(id) || len(in.Segments) < 1 || len(in.Segments) > shared.MaxSegmentsPerBatch {
		return shared.UploadURLs{}, ErrInvalid
	}
	for _, segment := range in.Segments {
		if segment.Validate() != nil {
			return shared.UploadURLs{}, ErrInvalid
		}
	}
	var out shared.UploadURLs
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = shared.UploadURLs{}
		var team, state string
		err := tx.QueryRow(ctx, `SELECT r.team_id, r.state FROM session_recordings r LEFT JOIN teams t ON t.team_id = r.team_id
 WHERE r.id = $1 AND r.machine_id = $2 AND (starts_with(r.team_id, $3) OR t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id))`, id, machineID, personalPrefix).Scan(&team, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state == recording.StateDeleted {
			return ErrDeleted
		}
		store, err := s.storeTx(ctx, tx, team)
		if err != nil {
			return err
		}
		for _, segment := range in.Segments {
			key, err := shared.RecordingSegmentKey(store.Config().Prefix, id, segment.Index)
			if err != nil {
				return ErrInvalid
			}
			upload, err := store.PresignPut(ctx, key, segment.Bytes, segment.SHA256, shared.URLLifetime)
			if err != nil {
				return err
			}
			out.Uploads = append(out.Uploads, upload)
		}
		return nil
	})
	return out, err
}

// Archived is POST /v1/machine/recordings/{id}/archived: the machine's first n segments are in the bucket. It only
// ever grows, and only the recording's own machine moves it.
func (s *Service) Archived(ctx context.Context, machineID, id string, n int) error {
	if !recording.ValidRecordingID(id) || n < 0 || n > maxArchivedSegments {
		return ErrInvalid
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var scope string
		err := tx.QueryRow(ctx, `UPDATE session_recordings r SET archived_segments = GREATEST(r.archived_segments, $3)
 WHERE r.id = $1 AND r.machine_id = $2 AND r.state <> 'deleted' AND (starts_with(r.team_id, $4) OR EXISTS(SELECT 1 FROM teams t
 WHERE t.team_id = r.team_id AND t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id))) RETURNING r.team_id`, id, machineID, n, personalPrefix).Scan(&scope)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || !isPersonalScope(scope) {
			return err
		}
		// A personal recording counts only where it has a place to be; the error undoes the update.
		_, err = s.storeTx(ctx, tx, scope)
		return err
	})
}

// archiveReplayTx fills out for an archive replay of recording id (already authorized) and returns whether the
// archive holds every segment of an ended recording.
func (s *Service) archiveReplayTx(ctx context.Context, tx *db.Tx, t target, id string, out *recording.Replay) error {
	var archived, segments int64
	var state string
	if err := tx.QueryRow(ctx, `SELECT archived_segments, segments, state FROM session_recordings WHERE id = $1`, id).Scan(&archived, &segments, &state); err != nil {
		return err
	}
	if archived < 1 {
		return ErrNotArchived
	}
	store, err := s.storeTx(ctx, tx, t.team)
	if err != nil {
		return err
	}
	out.Source = recording.SourceBucket
	var answerBytes int
	for i := 0; i < int(archived); i++ {
		key, err := shared.RecordingSegmentKey(store.Config().Prefix, id, i)
		if err != nil {
			return err
		}
		get, err := store.PresignGet(ctx, key, shared.URLLifetime)
		if err != nil {
			return err
		}
		answerBytes += len(get.URL)
		for k, v := range get.Headers {
			answerBytes += len(k) + len(v)
		}
		if answerBytes > connectorprotocol.MaximumSnapshotBytes {
			return fmt.Errorf("%w: archive replay of %d segments exceeds %d bytes", ErrInvalid, archived, connectorprotocol.MaximumSnapshotBytes)
		}
		out.Segments = append(out.Segments, get)
	}
	out.Final = state != recording.StateRecording && archived >= segments
	return nil
}

// maxArchivedSegments is the segment count no recording can exceed: shared.RecordingSegmentKey indexes end at 999999.
const maxArchivedSegments = 1000000

// pruneBudget bounds the segments one PruneArchive pass deletes, across all recordings, so a backlog never stalls the
// retention worker. A recording is deleted from its highest segment down and its archived count shrinks with it, so
// every pass makes progress and a huge or inflated count drains over several passes.
const pruneBudget = 1000

// PruneArchive deletes, from the team bucket, the segments of recordings that started more than
// config.Recordings.BucketRetentionDays ago, a bounded batch per call. An object that cannot be deleted keeps its
// row for the next pass. A workspace with no bucket now is skipped (its objects are its own, and the row keeps pointing at
// them until the index row's own retention removes it).
func (s *Service) PruneArchive(ctx context.Context) error {
	type expired struct {
		id, team           string
		archived, segments int64
		state              string
	}
	var batch []expired
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		batch = nil
		rows, err := tx.Query(ctx, `SELECT id, team_id, archived_segments, segments, state FROM session_recordings
 WHERE archived_segments > 0 AND started_at < $1 AND ($2 OR team_id IN (SELECT team_id FROM team_buckets)
 OR team_id IN (SELECT $3 || account_id FROM personal_buckets)) ORDER BY started_at LIMIT 50`,
			s.now().Add(-time.Duration(s.cfg.BucketRetentionDays)*24*time.Hour), s.buckets != nil && s.buckets.DefaultStorage(), personalPrefix)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e expired
			if err := rows.Scan(&e.id, &e.team, &e.archived, &e.segments, &e.state); err != nil {
				return err
			}
			batch = append(batch, e)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var failures []error
	budget := pruneBudget
	for _, e := range batch {
		if budget == 0 {
			break // next pass; every pass shrinks the oldest counts, so the backlog drains
		}
		// An ended recording's own segment count is the authorized inventory: a larger claimed count names
		// objects that never existed.
		count := min(e.archived, maxArchivedSegments)
		if e.state == "ended" {
			count = min(count, e.segments)
		}
		n := min(count, int64(budget))
		budget -= int(n)
		var store teambucket.ObjectStore
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			store, err = s.storeTx(ctx, tx, e.team)
			return err
		}); err != nil {
			failures = append(failures, err)
			continue
		}
		deleted := true
		for i := int(count) - 1; i >= int(count-n); i-- {
			key, err := shared.RecordingSegmentKey(store.Config().Prefix, e.id, i)
			if err == nil {
				err = store.Delete(ctx, key)
			}
			if err != nil {
				failures = append(failures, fmt.Errorf("delete archived segment %d of %s: %w", i, e.id, err))
				deleted = false
				break
			}
		}
		if !deleted {
			continue
		}
		// Segments above count-n are gone; a machine that archived more since is left for the next pass.
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE session_recordings SET archived_segments = $3 WHERE id = $1 AND archived_segments = $2`, e.id, e.archived, count-n)
			return err
		}); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
