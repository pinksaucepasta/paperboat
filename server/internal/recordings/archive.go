package recordings

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// ErrRestart means the server's storage changed before the recording was all copied: its copy starts again at the first
// segment, so it is never half in one place and half in another.
var ErrRestart = errors.New("the file storage changed; copy the recording again from its first segment")

// ErrNotArchived means no segment of the recording is in the bucket.
var ErrNotArchived = errors.New("the recording is not archived in the team bucket")

// Buckets opens the places a workspace's recordings can be (teambucket.Service): its own bucket, or its folder of the
// server's storage. DefaultStorage reports that the server has one.
type Buckets interface {
	OwnStore(ctx context.Context, tx *db.Tx, scope string) (teambucket.ObjectStore, error)
	ServerStore(ctx context.Context, tx *db.Tx, scope string) (teambucket.ObjectStore, error)
	DefaultStorage(ctx context.Context, tx *db.Tx) (bool, error)
}

// SetBuckets connects the service to the team buckets; without it the archive endpoints answer ErrNoBucket.
func (s *Service) SetBuckets(b Buckets) { s.buckets = b }

// archiveTx opens where one recording's archive is, so that no replay or removal ever looks in the wrong place: on the
// server's storage once its first upload link pointed there (onServer), else in the workspace's own bucket. A recording
// with nothing counted yet (archived 0) goes where new files go. It reports whether the place is the server's storage.
func (s *Service) archiveTx(ctx context.Context, tx *db.Tx, scope string, onServer bool, archived int64) (teambucket.ObjectStore, bool, error) {
	if s.buckets == nil {
		if isPersonalScope(scope) {
			return nil, false, ErrPersonal
		}
		return nil, false, ErrNoBucket
	}
	var store teambucket.ObjectStore
	var err error
	if onServer {
		store, err = s.buckets.ServerStore(ctx, tx, scope)
	} else if store, err = s.buckets.OwnStore(ctx, tx, scope); errors.Is(err, teambucket.ErrNotFound) && archived == 0 {
		store, err = s.buckets.ServerStore(ctx, tx, scope)
		onServer = err == nil
	}
	switch {
	case errors.Is(err, teambucket.ErrPersonal):
		return nil, false, ErrPersonal
	case errors.Is(err, teambucket.ErrNotFound):
		return nil, false, ErrNoBucket
	}
	return store, onServer, err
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
		var onServer, restart bool
		var archived int64
		err := tx.QueryRow(ctx, `SELECT r.team_id, r.state, r.archive_on_server, r.archive_restart, r.archived_segments FROM session_recordings r LEFT JOIN teams t ON t.team_id = r.team_id
 WHERE r.id = $1 AND r.machine_id = $2 AND (starts_with(r.team_id, $3) OR t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id))`, id, machineID, personalPrefix).Scan(&team, &state, &onServer, &restart, &archived)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state == recording.StateDeleted {
			return ErrDeleted
		}
		if restart {
			if !slices.ContainsFunc(in.Segments, func(segment shared.Segment) bool { return segment.Index == 0 }) {
				return ErrRestart
			}
			if _, err := tx.Exec(ctx, `UPDATE session_recordings SET archive_restart = false, archived_segments = 0 WHERE id = $1`, id); err != nil {
				return err
			}
			archived = 0
		}
		store, nowOnServer, err := s.archiveTx(ctx, tx, team, onServer, archived)
		if errors.Is(err, ErrNoBucket) && archived > 0 && !onServer {
			// The own bucket holding its first part was removed: the rest cannot join it, ever. The machine is told so for
			// this recording alone (ErrNoBucket would stop all its uploads).
			has, err := s.buckets.DefaultStorage(ctx, tx)
			if err != nil {
				return err
			}
			if has {
				return ErrPersonal
			}
		}
		if err != nil {
			return err
		}
		if nowOnServer && !onServer {
			if _, err := tx.Exec(ctx, `UPDATE session_recordings SET archive_on_server = true WHERE id = $1`, id); err != nil {
				return err
			}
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
		var onServer, restart bool
		var archived int64
		err := tx.QueryRow(ctx, `UPDATE session_recordings r SET archived_segments = GREATEST(r.archived_segments, $3)
 WHERE r.id = $1 AND r.machine_id = $2 AND r.state <> 'deleted' AND (starts_with(r.team_id, $4) OR EXISTS(SELECT 1 FROM teams t
 WHERE t.team_id = r.team_id AND t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id))) RETURNING r.team_id, r.archive_on_server, r.archive_restart, r.archived_segments`, id, machineID, n, personalPrefix).Scan(&scope, &onServer, &restart, &archived)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err == nil && restart { // it counted what went to the storage before; the error undoes the update
			return ErrRestart
		}
		if err != nil || !isPersonalScope(scope) {
			return err
		}
		// A personal recording counts only where it has a place to be; the error undoes the update.
		_, _, err = s.archiveTx(ctx, tx, scope, onServer, archived)
		return err
	})
}

// archiveReplayTx fills out for an archive replay of recording id (already authorized); out.Final says that the archive
// holds every segment of an ended recording. With complete, any other archive is ErrNotArchived. A copy that starts again in
// another storage is none: what was counted is in the old one, and its machine still has all of it.
func (s *Service) archiveReplayTx(ctx context.Context, tx *db.Tx, t target, id string, complete bool, out *recording.Replay) error {
	var archived, segments int64
	var state string
	var onServer, restart bool
	if err := tx.QueryRow(ctx, `SELECT archived_segments, segments, state, archive_on_server, archive_restart FROM session_recordings WHERE id = $1`, id).Scan(&archived, &segments, &state, &onServer, &restart); err != nil {
		return err
	}
	out.Final = state != recording.StateRecording && archived >= segments
	if restart || archived < 1 || complete && !out.Final {
		return ErrNotArchived
	}
	store, _, err := s.archiveTx(ctx, tx, t.team, onServer, archived)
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
		onServer           bool
	}
	var batch []expired
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		batch = nil
		var onServer bool
		if s.buckets != nil {
			var err error
			if onServer, err = s.buckets.DefaultStorage(ctx, tx); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT id, team_id, archived_segments, segments, state, archive_on_server FROM session_recordings
 WHERE archived_segments > 0 AND started_at < $1 AND (archive_on_server AND $2 OR NOT archive_on_server AND (team_id IN (SELECT team_id FROM team_buckets)
 OR team_id IN (SELECT $3 || account_id FROM personal_buckets))) ORDER BY started_at LIMIT 50`,
			s.now().Add(-time.Duration(s.cfg.BucketRetentionDays)*24*time.Hour), onServer, personalPrefix)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e expired
			if err := rows.Scan(&e.id, &e.team, &e.archived, &e.segments, &e.state, &e.onServer); err != nil {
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
			store, _, err = s.archiveTx(ctx, tx, e.team, e.onServer, e.archived)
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
