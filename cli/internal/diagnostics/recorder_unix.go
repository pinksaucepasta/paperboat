package diagnostics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"
)

// failureBytes bounds the second ring, which holds only warnings and errors.
const failureBytes = 4 << 20

type Recorder struct {
	memory *MemoryRing
	disk   *DiskRing
	// failures keeps warnings and errors after routine records have pushed them out of disk. Best effort.
	failures *DiskRing
	clock    func() time.Time
	repeats  repeatLimiter
}

type recorderContextKey struct{}

// WithRecorder lends the process-owned recorder to components. The process
// owner closes it after all components and diagnostic producers have stopped.
func WithRecorder(ctx context.Context, recorder *Recorder) context.Context {
	return context.WithValue(ctx, recorderContextKey{}, recorder)
}

func FromContext(ctx context.Context) *Recorder {
	if ctx == nil {
		return nil
	}
	recorder, _ := ctx.Value(recorderContextKey{}).(*Recorder)
	return recorder
}

// NewMemoryRecorder keeps bounded local evidence when persistent storage cannot
// be opened. The caller must expose the unavailable persistence state.
func NewMemoryRecorder() *Recorder {
	return &Recorder{memory: &MemoryRing{}, clock: time.Now}
}

func NewRecorder(config DiskConfig) (*Recorder, error) {
	disk, err := NewDiskRing(config)
	if err != nil {
		return nil, err
	}
	clock := config.Clock
	if clock == nil {
		clock = time.Now
	}
	config.Directory, config.MaximumBytes = filepath.Join(config.Directory, "failures"), failureBytes
	failures, _ := NewDiskRing(config)
	return &Recorder{memory: &MemoryRing{}, disk: disk, failures: failures, clock: clock}, nil
}

func (r *Recorder) Record(category, code, severity string, fields map[string]string) error {
	return r.RecordWithSupportReference(category, code, severity, "", fields)
}

func (r *Recorder) RecordWithSupportReference(category, code, severity, reference string, fields map[string]string) error {
	if r == nil || r.memory == nil || r.clock == nil {
		return ErrInvalid
	}
	if site := fields["source_function"]; site != "" && r.repeats.suppress(repeatClass(category, code, severity, fields), r.clock()) {
		return nil
	}
	event, err := NewEventWithSupportReference(r.clock().UTC(), category, code, severity, reference, knownFields(fields))
	if err != nil {
		return err
	}
	if r.disk == nil {
		return r.memory.Record(event)
	}
	if severity != "info" && r.failures != nil {
		_ = r.failures.Record(event)
	}
	return errors.Join(r.memory.Record(event), r.disk.Record(event))
}

func (r *Recorder) Recent() []Event {
	if r == nil || r.memory == nil {
		return nil
	}
	return r.memory.Snapshot()
}

func (r *Recorder) ReadDisk(ctx context.Context, maximum int64) ([]byte, error) {
	if r == nil || r.disk == nil {
		return nil, ErrInvalid
	}
	return r.disk.ReadAll(ctx, maximum)
}

func (r *Recorder) ReadDiskTail(ctx context.Context, maximum int64) ([]byte, error) {
	if r == nil || r.disk == nil {
		return nil, ErrInvalid
	}
	// Each ring refuses to be asked for more than it holds.
	if r.failures == nil || maximum <= failureBytes {
		return r.disk.ReadTail(ctx, min(maximum, r.disk.config.MaximumBytes))
	}
	recent, err := r.disk.ReadTail(ctx, min(maximum-failureBytes, r.disk.config.MaximumBytes))
	if err != nil {
		return nil, err
	}
	older, err := r.failures.ReadTail(ctx, r.failures.config.MaximumBytes)
	if err != nil {
		return recent, nil
	}
	return append(olderThan(older, recent), recent...), nil
}

func (r *Recorder) Flush(ctx context.Context) error {
	if r == nil {
		return ErrInvalid
	}
	if r.disk == nil {
		return nil
	}
	err := r.disk.Flush(ctx)
	if r.failures != nil {
		_ = r.failures.Flush(ctx)
	}
	return err
}

func (r *Recorder) Stats() DiskStats {
	if r == nil || r.disk == nil {
		return DiskStats{}
	}
	return r.disk.Stats()
}

func (r *Recorder) Close() error {
	if r == nil || r.disk == nil {
		return nil
	}
	err := r.disk.Close()
	if r.failures != nil {
		_ = r.failures.Close()
	}
	return err
}

func (r *Recorder) CloseContext(ctx context.Context) error {
	if r == nil || r.disk == nil {
		return nil
	}
	err := r.disk.CloseContext(ctx)
	if r.failures != nil {
		_ = r.failures.CloseContext(ctx)
	}
	return err
}

// FailureTail is the newest warnings and errors, for another process's bundle.
func (r *Recorder) FailureTail(ctx context.Context) ([]byte, error) {
	if r == nil || r.failures == nil {
		return nil, nil
	}
	if err := r.failures.Flush(ctx); err != nil {
		return nil, err
	}
	return r.failures.ReadTail(ctx, r.failures.config.MaximumBytes)
}

// olderThan is the start of failures, up to the first record that recent already reaches back to.
func olderThan(failures, recent []byte) []byte {
	first, ok := lineTime(recent)
	if !ok {
		return failures
	}
	end := 0
	for end < len(failures) {
		at, ok := lineTime(failures[end:])
		if !ok || !at.Before(first) {
			break
		}
		end += bytes.IndexByte(failures[end:], '\n') + 1
	}
	return failures[:end:end]
}

// lineTime is the time of the first record of NDJSON data.
func lineTime(data []byte) (time.Time, bool) {
	index := bytes.IndexByte(data, '\n')
	if index < 0 {
		return time.Time{}, false
	}
	var event struct {
		At time.Time `json:"at"`
	}
	if json.Unmarshal(data[:index], &event) != nil {
		return time.Time{}, false
	}
	return event.At, true
}

// knownFields is fields without the names an event does not have, so that one such name does not lose the event. Values
// are still checked.
func knownFields(fields map[string]string) map[string]string {
	known := cloneFields(fields)
	for key := range known {
		if !allowedFields[key] && key != "message" && key != "error_message" {
			delete(known, key)
		}
	}
	return known
}
