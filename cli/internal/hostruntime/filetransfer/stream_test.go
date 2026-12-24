package filetransfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

func shortCheckpoints(t *testing.T) {
	t.Helper()
	previous := checkpointBytes
	checkpointBytes = 1024
	t.Cleanup(func() { checkpointBytes = previous })
}

func patternData(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*7 + i>>8)
	}
	return data
}

// watchedBody delivers data in small reads and lets a hook run before each one.
type watchedBody struct {
	data   []byte
	before func(delivered int)
	fail   error
}

func (b *watchedBody) Read(p []byte) (int, error) {
	if b.before != nil {
		b.before(len(b.data))
	}
	if len(b.data) == 0 {
		if b.fail != nil {
			return 0, b.fail
		}
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), 512)], b.data)
	b.data = b.data[n:]
	return n, nil
}

func committed(t *testing.T, durable *store.Store, id string) int64 {
	t.Helper()
	transfer, err := durable.FileTransfer(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return transfer.CommittedOffset
}

func TestSegmentStreamsOneBodyAndCommitsAtCheckpoints(t *testing.T) {
	shortCheckpoints(t)
	service, durable, _ := newService(t)
	data := patternData(5000)
	created, err := service.Create(context.Background(), requestFor(data))
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	var seen []int64
	body := &watchedBody{data: data}
	body.before = func(int) {
		if offset := committed(t, durable, id); len(seen) == 0 || seen[len(seen)-1] != offset {
			seen = append(seen, offset)
		}
	}
	got, err := service.AppendSegment(context.Background(), id, 0, body)
	if err != nil || got.CommittedOffset != int64(len(data)) {
		t.Fatalf("segment=%#v err=%v", got, err)
	}
	if len(seen) < 4 || seen[0] != 0 || seen[1] != 1024 || seen[2] != 2048 {
		t.Fatalf("offsets committed while the body was still arriving: %v", seen)
	}
	if done, err := service.Complete(context.Background(), id); err != nil || done.State != "published" {
		t.Fatalf("complete=%#v err=%v", done, err)
	}
}

func TestSegmentCutKeepsEverythingThatArrivedAndResumes(t *testing.T) {
	shortCheckpoints(t)
	service, durable, _ := newService(t)
	data := patternData(5000)
	created, err := service.Create(context.Background(), requestFor(data))
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	cut := errors.New("connection reset")
	_, err = service.AppendSegment(context.Background(), id, 0, &watchedBody{data: data[:3000], fail: cut})
	if err == nil {
		t.Fatal("a cut body must be an error")
	}
	if offset := committed(t, durable, id); offset != 3000 {
		t.Fatalf("committed %d after a cut at 3000: the resume would resend what arrived", offset)
	}
	if _, err := service.AppendSegment(context.Background(), id, 3000, bytes.NewReader(data[3000:])); err != nil {
		t.Fatal(err)
	}
	if done, err := service.Complete(context.Background(), id); err != nil || done.State != "published" {
		t.Fatalf("complete=%#v err=%v", done, err)
	}
}

func TestSegmentCutByTheCallerStillKeepsTheArrivedBytes(t *testing.T) {
	shortCheckpoints(t)
	service, durable, _ := newService(t)
	data := patternData(5000)
	created, err := service.Create(context.Background(), requestFor(data))
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	ctx, cancel := context.WithCancel(context.Background())
	body := &watchedBody{data: data}
	body.before = func(left int) {
		if left <= len(data)-2500 {
			cancel()
		}
	}
	if _, err := service.AppendSegment(ctx, id, 0, body); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if offset := committed(t, durable, id); offset < 2560 || offset > 3072 {
		t.Fatalf("committed %d after the caller left at ~2500", offset)
	}
}

func TestSegmentIsBoundedAndKeepsItsValidPrefix(t *testing.T) {
	service, durable, _ := newService(t)
	size := int64(protocol.FileTransferSegmentBytes) + 4096
	request := requestFor(nil)
	request.Files[0].Size = size
	created, err := service.Create(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	_, err = service.AppendSegment(context.Background(), id, 0, io.LimitReader(zeros{}, size))
	if !hasCode(err, InvalidSize) {
		t.Fatalf("a segment longer than the bound: %v", err)
	}
	if offset := committed(t, durable, id); offset != protocol.FileTransferSegmentBytes {
		t.Fatalf("committed %d, want the segment bound", offset)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// An update runs two generations over one spool. A sender that reconnects to the new one while the old one still ends
// the cut stream waits for it: one writer at a time, and the bytes the old one commits then stay in the file.
func TestSegmentOfTheNextGenerationWaitsForTheLastOne(t *testing.T) {
	shortCheckpoints(t)
	old, durable, root := newService(t)
	next, err := New(Config{Root: root, LocalMachineID: "machine_local", Store: durable, Now: old.config.Now})
	if err != nil {
		t.Fatal(err)
	}
	data := patternData(5000)
	created, err := old.Create(context.Background(), requestFor(data))
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	cut := errors.New("connection reset")
	ended := make(chan error, 1)
	var wrote atomic.Bool
	started := false
	// 900 bytes arrived and none is committed when the next generation is asked to write from the same offset.
	_, err = old.AppendSegment(context.Background(), id, 0, &watchedBody{data: data[:900], fail: cut, before: func(left int) {
		if left != 0 || started {
			return
		}
		started = true
		go func() {
			_, err := next.AppendSegment(context.Background(), id, 0, &watchedBody{data: data[:100], fail: cut, before: func(int) { wrote.Store(true) }})
			ended <- err
		}()
		select {
		case err := <-ended:
			t.Errorf("the next generation did not wait: %v", err)
			ended <- err
		case <-time.After(100 * time.Millisecond):
		}
	}})
	if err == nil {
		t.Fatal("a cut stream succeeded")
	}
	if err := <-ended; !hasCode(err, OffsetConflict) || wrote.Load() {
		t.Fatalf("the next generation: err=%v, wrote=%v; want an offset conflict before it reads", err, wrote.Load())
	}
	offset := committed(t, durable, id)
	if offset != 900 {
		t.Fatalf("committed %d, want the 900 bytes the last generation got", offset)
	}
	if _, err := next.AppendSegment(context.Background(), id, offset, bytes.NewReader(data[offset:])); err != nil {
		t.Fatal(err)
	}
	if done, err := next.Complete(context.Background(), id); err != nil || done.State != "published" {
		t.Fatalf("complete=%#v err=%v", done, err)
	}
}

// The worker an update replaced still writes a file whose lease ran out: the next worker's cleanup leaves it alone.
func TestCleanupOfTheNextGenerationLeavesAFileTheLastOneWrites(t *testing.T) {
	old, durable, root := newService(t)
	next, err := New(Config{Root: root, LocalMachineID: "machine_local", Store: durable, Now: func() time.Time { return old.config.Now().Add(Retention) }})
	if err != nil {
		t.Fatal(err)
	}
	data := patternData(500)
	created, err := old.Create(context.Background(), requestFor(data))
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	cleaned := false
	_, err = old.AppendSegment(context.Background(), id, 0, io.MultiReader(bytes.NewReader(data[:200]), readerFunc(func([]byte) (int, error) {
		cleaned = true
		if err := next.CleanupExpired(context.Background()); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		return 0, io.EOF
	}), bytes.NewReader(data[200:])))
	if err != nil || !cleaned {
		t.Fatalf("append: %v, cleaned %v", err, cleaned)
	}
	if done, err := old.Complete(context.Background(), id); err != nil || done.State != "published" {
		t.Fatalf("complete=%#v err=%v", done, err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A stream that waits for its file holds no slot: with every slot but one waiting, an unrelated transfer still starts.
func TestAWaitForTheLastGenerationHoldsNoSlot(t *testing.T) {
	service, _, _ := newService(t)
	created, err := service.Create(context.Background(), requestFor([]byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	file, err := openSpoolFile(service.partialPath(created[0].ID), true)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if locked, err := tryLockSpoolFile(file); err != nil || !locked {
		t.Fatalf("lock: %v %v", locked, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		_, err := service.Append(ctx, created[0].ID, 0, bytes.NewReader([]byte("x")))
		ended <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if active := service.ActiveCount(); active != 0 {
		t.Errorf("a waiting stream holds %d slot", active)
	}
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("append: %v", err)
	}
}

func TestSegmentOnASlowLinkCommitsByTimeNotOnlyByBytes(t *testing.T) {
	previousBytes, previousInterval, previousStep := checkpointBytes, checkpointInterval, copyStepBytes
	checkpointBytes, checkpointInterval, copyStepBytes = 1<<30, 20*time.Millisecond, 512
	t.Cleanup(func() {
		checkpointBytes, checkpointInterval, copyStepBytes = previousBytes, previousInterval, previousStep
	})
	service, durable, _ := newService(t)
	data := patternData(4096)
	created, err := service.Create(context.Background(), requestFor(data))
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	var seen int64
	body := &watchedBody{data: data}
	body.before = func(left int) {
		time.Sleep(5 * time.Millisecond)
		if left > 0 {
			seen = max(seen, committed(t, durable, id))
		}
	}
	if _, err := service.AppendSegment(context.Background(), id, 0, body); err != nil {
		t.Fatal(err)
	}
	if seen == 0 || seen >= int64(len(data)) {
		t.Fatalf("highest offset committed before the end: %d", seen)
	}
}
