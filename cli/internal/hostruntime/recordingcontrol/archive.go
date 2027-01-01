package recordingcontrol

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

const (
	archiveInterval = 30 * time.Second
	retryBase       = 5 * time.Second
	retryMax        = 15 * time.Minute
	batchesPerPass  = 4
	putLimit        = 90 * time.Second
)

// ErrNoBucket means the workspace has nowhere to keep recordings.
var ErrNoBucket = errors.New("there is no bucket for recordings")

// ErrPersonal means the recording is personal on a server with plans: it is never copied.
var ErrPersonal = errors.New("a personal recording is not copied to a bucket")

// ErrRestart means the server's file storage changed before the recording was all copied: it is copied again from its start.
var ErrRestart = errors.New("the file storage changed; the recording is copied again")

// Archive is what the machine asks Paperboat for to copy closed segments to the team bucket. Segment files are
// already ciphertext; Paperboat only signs where they may go.
type Archive interface {
	UploadURLs(ctx context.Context, recordingID string, segments []teambucket.Segment) ([]teambucket.Authority, error)
	Archived(ctx context.Context, recordingID string, segments int) error
}

// Put sends one segment file to its presigned URL.
type Put func(ctx context.Context, upload teambucket.Authority, data []byte) error

func (c *Controller) archiveLoop(ctx context.Context) {
	defer safego.Report()
	defer close(c.archiveDone)
	ticker := time.NewTicker(archiveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.archive(ctx)
		}
	}
}

// archiveState is one workspace's archive progress: its bucket failing or missing never holds up another workspace's.
type archiveState struct {
	next     time.Time // the earliest next attempt
	failures int       // the streak behind it
	// The workspace has no bucket as of policy notice noBucketAt (-1: not known): setting one publishes the policy, so
	// nothing is asked before the next refresh.
	noBucketAt int64
}

// archive copies segments that closed since the last pass to their workspace's bucket, oldest recording first, a bounded
// number of batches per workspace and pass. A failure keeps the position: the next pass resumes there, later with growing waits.
func (c *Controller) archive(ctx context.Context) {
	if c.config.Archive == nil || c.config.Put == nil {
		return
	}
	notices := c.policyNotices.Load() // before asking: a bucket set meanwhile moves it again
	metas, err := c.config.Sessions.Recordings()
	if err != nil {
		return
	}
	byWorkspace := map[string][]recordings.Meta{}
	for _, meta := range metas {
		byWorkspace[meta.TeamID] = append(byWorkspace[meta.TeamID], meta)
	}
	for teamID := range c.archives {
		if len(byWorkspace[teamID]) == 0 {
			delete(c.archives, teamID)
		}
	}
	for teamID, metas := range byWorkspace {
		state := c.archives[teamID]
		if state == nil {
			state = &archiveState{noBucketAt: -1}
			c.archives[teamID] = state
		}
		if state.noBucketAt == notices || c.config.Now().Before(state.next) {
			continue
		}
		switch err := c.archiveWorkspace(ctx, metas); {
		case errors.Is(err, ErrNoBucket):
			state.noBucketAt = notices
		case err != nil:
			state.failures++
			state.next = c.config.Now().Add(backoff.Retry(state.failures, retryBase, retryMax))
			diagnosticlog.TryInfo("recording segments could not be copied to the bucket; retrying", "failures", fmt.Sprint(state.failures), "error", err)
		default:
			state.failures, state.next = 0, time.Time{}
		}
	}
}

func (c *Controller) archiveWorkspace(ctx context.Context, metas []recordings.Meta) error {
	for left, i := batchesPerPass, len(metas)-1; i >= 0 && left > 0; i-- { // List is newest first
		meta := metas[i]
		for left > 0 && c.archivedCount(meta.ID) < int(meta.Segments) {
			left--
			if err := c.archiveBatch(ctx, meta); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Controller) archivedCount(id string) int {
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	return c.ledger.Archived[id]
}

func (c *Controller) archiveBatch(ctx context.Context, meta recordings.Meta) error {
	first := c.archivedCount(meta.ID)
	last := min(int(meta.Segments), first+teambucket.MaxSegmentsPerBatch)
	files := make([][]byte, 0, last-first)
	specs := make([]teambucket.Segment, 0, last-first)
	for index := first; index < last; index++ {
		data, err := c.config.Sessions.RecordingSegment(meta.ID, uint32(index))
		if errors.Is(err, recordings.ErrNotFound) {
			// Pruned for quota before it was copied: nothing is left to upload, so the loop must not retry it forever.
			c.setArchived(meta.ID, int(meta.Segments))
			diagnosticlog.TryWarn("a recording was deleted before it was copied to the team bucket")
			return nil
		}
		if err != nil {
			return fmt.Errorf("read segment %d: %w", index, err)
		}
		sum := sha256.Sum256(data)
		files, specs = append(files, data), append(specs, teambucket.Segment{Index: index, Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
	}
	uploads, err := c.config.Archive.UploadURLs(ctx, meta.ID, specs)
	if errors.Is(err, ErrPersonal) {
		c.setArchived(meta.ID, math.MaxInt32) // for good, also while it still records
		return nil
	}
	if errors.Is(err, ErrRestart) {
		c.setArchived(meta.ID, 0)
		return nil
	}
	if err != nil {
		return err
	}
	if len(uploads) != len(files) {
		return errors.New("Paperboat answered with the wrong number of upload addresses")
	}
	for i, upload := range uploads {
		putCtx, cancel := context.WithTimeout(ctx, putLimit)
		err := c.config.Put(putCtx, upload, files[i])
		cancel()
		if err != nil {
			return fmt.Errorf("upload segment %d: %w", first+i, err)
		}
	}
	if err := c.config.Archive.Archived(ctx, meta.ID, last); errors.Is(err, ErrRestart) {
		c.setArchived(meta.ID, 0)
		return nil
	} else if err != nil {
		return err
	}
	c.setArchived(meta.ID, last)
	return nil
}

// setArchived records that nothing before segment n is left to copy.
func (c *Controller) setArchived(id string, n int) {
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	c.ledger.Archived[id] = n
	if err := c.ledger.save(); err != nil {
		diagnosticlog.TryWarn("the recording ledger could not be saved; segments may be uploaded again", "error", err)
	}
}

// UploadURLs calls the Archive endpoints with the machine's own credential and proof.
func (f *Fetcher) UploadURLs(ctx context.Context, recordingID string, segments []teambucket.Segment) ([]teambucket.Authority, error) {
	var out teambucket.UploadURLs
	err := f.call(ctx, http.MethodPost, teambucket.UploadURLsPath(recordingID), teambucket.UploadRequest{Segments: segments}, &out)
	var refused *refusal
	if errors.As(err, &refused) && refused.status == http.StatusConflict {
		switch refused.code {
		case teambucket.CodePersonal:
			return nil, ErrPersonal
		case teambucket.CodeRestart:
			return nil, ErrRestart
		}
		return nil, ErrNoBucket
	}
	return out.Uploads, err
}

func (f *Fetcher) Archived(ctx context.Context, recordingID string, segments int) error {
	err := f.call(ctx, http.MethodPost, teambucket.ArchivedPath(recordingID), teambucket.ArchivedRequest{Segments: segments}, &struct{}{})
	var refused *refusal
	if errors.As(err, &refused) && refused.code == teambucket.CodeRestart {
		return ErrRestart
	}
	return err
}

// PutObject is the production Put: one PUT with exactly the headers the server signed. The bucket's answer is
// the team's own business, so only its status is reported.
func PutObject(client *http.Client) Put {
	return func(ctx context.Context, upload teambucket.Authority, data []byte) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodPut, upload.URL, bytes.NewReader(data))
		if err != nil {
			return err
		}
		for name, value := range upload.Headers {
			request.Header.Set(name, value)
		}
		request.ContentLength = int64(len(data))
		response, err := client.Do(request)
		if err != nil {
			return fmt.Errorf("the bucket did not answer: %w", err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		if response.StatusCode < 200 || response.StatusCode > 299 {
			return fmt.Errorf("the bucket answered %d", response.StatusCode)
		}
		return nil
	}
}
