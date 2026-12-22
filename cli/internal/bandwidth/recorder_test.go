package bandwidth

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

type testSink struct {
	mu      sync.Mutex
	fail    bool
	reports map[string]api.NativeUsageReport
}

func (*testSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	return nativeflow.Receipt{}, nil
}

func (s *testSink) ReportNativeUsage(_ context.Context, reports []api.NativeUsageReport, _, _ int64, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("offline")
	}
	if s.reports == nil {
		s.reports = map[string]api.NativeUsageReport{}
	}
	for _, r := range reports {
		s.reports[key(r)] = r
	}
	return nil
}
func newTestRecorder(t testing.TB, sink *testSink) *Recorder {
	t.Helper()
	r, err := Open(filepath.Join(t.TempDir(), "usage.json"), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return r
}

type partialConn struct{ net.Conn }

func (partialConn) Read(p []byte) (int, error)  { copy(p, "abc"); return min(len(p), 3), io.EOF }
func (partialConn) Write(p []byte) (int, error) { return min(len(p), 2), io.ErrShortWrite }

func TestSuccessfulPartialIO(t *testing.T) {
	r := newTestRecorder(t, &testSink{})
	conn := r.Wrap(partialConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}, directly)
	if n, err := conn.Read(make([]byte, 8)); n != 3 || !errors.Is(err, io.EOF) {
		t.Fatalf("partial read %d %v", n, err)
	}
	if n, err := conn.Write([]byte("abcd")); n != 2 || !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("partial write %d %v", n, err)
	}
	r.settle(true)
	if got, want := usageByPath(r), (map[Path][2]int64{{Mode: "direct"}: {3, 2}}); !maps.Equal(got, want) {
		t.Fatalf("usage %+v, want %+v", got, want)
	}
}

// usageByPath sums the upload and download bytes of every counter by path.
func usageByPath(r *Recorder) map[Path][2]int64 {
	sums := map[Path][2]int64{}
	for _, value := range r.state.Counters {
		p := Path{Mode: value.Report.Mode, NodeID: value.Report.NodeID}
		sums[p] = [2]int64{sums[p][0] + value.Report.UploadBytes, sums[p][1] + value.Report.DownloadBytes}
	}
	return sums
}

// Bytes are attributed to what carried them once they had time to leave, never to the path the peer happens to have
// when they are counted: a transfer that moves from a direct path to a relay and back is split where it moved.
func TestUsageIsAttributedToWhatCarriedIt(t *testing.T) {
	const mb = 1 << 20
	r := newTestRecorder(t, &testSink{})
	path := &carried{}
	conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "file_transfer"}, path)
	_, _ = conn.Read(make([]byte, 4*mb))
	_, _ = conn.Write(make([]byte, mb))
	r.settle(false)
	if len(r.state.Counters) != 0 {
		t.Fatalf("bytes attributed before they had time to leave: %+v", r.state.Counters)
	}
	path.node, path.up, path.down = "node_1", 3*mb, mb // the relay's packets are only counted now
	_, _ = conn.Read(make([]byte, 4*mb))
	r.settle(false)
	path.up += 2 * mb // half of the second read crossed the relay too
	r.settle(false)
	path.node = ""
	_, _ = conn.Read(make([]byte, 10)) // back on the direct path
	r.settle(true)
	want := map[Path][2]int64{{Mode: "relay", NodeID: "node_1"}: {5 * mb, mb}, {Mode: "direct"}: {3*mb + 10, 0}}
	if got := usageByPath(r); !maps.Equal(got, want) {
		t.Fatalf("usage %+v, want %+v", got, want)
	}
}

// The host meters private HTTP/3 as the origin's HTTP/1, whose headers are larger than what the relay carried: a peer that
// is only relayed has no direct bytes.
func TestRelayedPrivateHTTPHasNoDirectBytes(t *testing.T) {
	r := newTestRecorder(t, &testSink{})
	path := &carried{node: "node_1", up: 300, down: 9000}
	for range 3 {
		conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "private_http", Reverse: true}, path)
		_, _ = conn.Write(make([]byte, 400))
		_, _ = conn.Read(make([]byte, 3100))
	}
	r.settle(true)
	want := map[Path][2]int64{{Mode: "relay", NodeID: "node_1"}: {1200, 9300}}
	if got := usageByPath(r); !maps.Equal(got, want) {
		t.Fatalf("usage %+v, want %+v", got, want)
	}
}

// The last bytes of a stream are counted when the recorder closes, and an edge stream is always the edge's.
func TestEdgeUsageAndLastBytes(t *testing.T) {
	sink := &testSink{}
	r := newTestRecorder(t, sink)
	conn := r.Wrap(partialConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}, Edge{})
	_, _ = conn.Read(make([]byte, 8))
	if err := r.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sink.reports) != 1 {
		t.Fatalf("reports %+v", sink.reports)
	}
	for _, report := range sink.reports {
		if report.Mode != "edge" || report.UploadBytes != 3 {
			t.Fatalf("report %+v", report)
		}
	}
}

func TestOriginReverseDirections(t *testing.T) {
	r := newTestRecorder(t, &testSink{})
	c := r.Wrap(partialConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "private_http", Reverse: true}, directly)
	_, _ = c.Read(make([]byte, 8))
	_, _ = c.Write([]byte("abcd"))
	r.settle(true)
	for _, v := range r.state.Counters {
		if v.Report.UploadBytes != 2 || v.Report.DownloadBytes != 3 {
			t.Fatalf("origin directions %+v", v.Report)
		}
	}
}

func TestOfflineRestartAbsoluteCountersAndBuckets(t *testing.T) {
	sink := &testSink{fail: true}
	path := filepath.Join(t.TempDir(), "usage.json")
	r, err := Open(path, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}
	now := time.Now().UTC().Truncate(time.Minute)
	r.add(b, Path{Mode: "direct"}, 100, true, now)
	r.add(b, Path{Mode: "direct"}, 50, false, now.Add(time.Minute))
	if err = r.Close(context.Background()); err == nil {
		t.Fatal("offline persistence failure hidden")
	}
	sink.fail = false
	r, err = Open(path, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(context.Background())
	if err = r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.add(b, Path{Mode: "direct"}, 25, true, now)
	if err = r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var up, down int64
	for _, v := range sink.reports {
		up += v.UploadBytes
		down += v.DownloadBytes
	}
	if up != 125 || down != 50 || len(sink.reports) != 2 {
		t.Fatalf("replay/buckets up=%d down=%d buckets=%d", up, down, len(sink.reports))
	}
}

func TestConcurrentBoundedCountersAndExplicitLoss(t *testing.T) {
	r := newTestRecorder(t, &testSink{})
	now := time.Now().UTC()
	b := Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 100 {
				r.add(b, Path{Mode: "direct"}, 10, true, now)
			}
		}()
	}
	workers.Wait()
	for _, v := range r.state.Counters {
		if v.Report.UploadBytes != 8000 {
			t.Fatalf("concurrent bytes %d", v.Report.UploadBytes)
		}
	}
	r.mu.Lock()
	for len(r.state.Counters) < maxCounters {
		r.state.Counters[string(rune(len(r.state.Counters)))] = counter{Dirty: true}
	}
	r.mu.Unlock()
	r.add(Binding{AccessSessionID: "another", StreamID: "other", Consumer: "terminal"}, Path{Mode: "direct"}, 17, true, now)
	if r.Snapshot().UnrecordedBytes != 17 || len(r.state.Counters) != maxCounters {
		t.Fatal("overflow not bounded/visible")
	}
	// Artificial saturation fixture is not a valid report queue.
	r.mu.Lock()
	r.state.Counters = map[string]counter{}
	r.mu.Unlock()
}

func TestUncleanRestartAndCorruptStateMarkIncomplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	sink := &testSink{}
	r, err := Open(path, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.add(Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}, Path{Mode: "direct"}, 10, true, time.Now().UTC())
	if err = r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Simulate process termination after durable persistence, without clean drain.
	r.cancel()
	<-r.done
	r, err = Open(path, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Snapshot().Incomplete {
		t.Fatal("unclean restart presented complete accounting")
	}
	if err = r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("interrupted JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = Open(path, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(context.Background())
	if !r.Snapshot().Incomplete {
		t.Fatal("corrupt state presented complete accounting")
	}
	if body, err := os.ReadFile(path + ".corrupt"); err != nil || string(body) != "interrupted JSON" {
		t.Fatalf("bounded recovery evidence missing: %v", err)
	}
}

type blockingSink struct {
	entered chan struct{}
	release chan struct{}
}

func (*blockingSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	return nativeflow.Receipt{}, nil
}

func (s *blockingSink) ReportNativeUsage(ctx context.Context, _ []api.NativeUsageReport, _, _ int64, _ bool) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestFlushAndCloseRespectDeadlineBehindActiveFlush(t *testing.T) {
	sink := &blockingSink{entered: make(chan struct{}, 1), release: make(chan struct{})}
	r, err := Open(filepath.Join(t.TempDir(), "usage.json"), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- r.Flush(context.Background()) }()
	<-sink.entered
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := r.Flush(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting flush: %v", err)
	}
	if err := r.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting close: %v", err)
	}
	r.mu.Lock()
	markedClean := r.state.CleanShutdown
	r.mu.Unlock()
	if markedClean {
		t.Fatal("expired close marked an active recorder clean")
	}
	close(sink.release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFlushPreservesPrivateStorageAndDeliveryCauses(t *testing.T) {
	sink := &testSink{fail: true}
	r := newTestRecorder(t, sink)
	err := r.Flush(context.Background())
	var failure recorderFailure
	if !errors.As(err, &failure) || failure.DiagnosticStage() != "control_request" || err.Error() != "bandwidth reporting failed" {
		t.Fatalf("delivery classification: %v", err)
	}
	originalPath := r.path
	r.path = filepath.Join(t.TempDir(), "missing-private-directory", "usage.json")
	err = r.Flush(context.Background())
	var pathError *os.PathError
	if !errors.As(err, &pathError) || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &failure) || failure.DiagnosticStage() != "diagnostic_storage" || err.Error() != "bandwidth reporting failed" {
		t.Fatalf("storage classification: %v", err)
	}
	r.path = originalPath
	sink.fail = false
	if err := r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// PR-03: one report at start, then only changes, at most one per batchInterval; an idle recorder
// sends nothing however long it runs.
func TestIdleRecorderReportsOnceThenOnlyChangesBatched(t *testing.T) {
	sink := &testSink{}
	r := newTestRecorder(t, sink)
	now := time.Now()
	if r.idle(now) {
		t.Fatal("a recorder that never reported skipped its first report")
	}
	if err := r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r.idle(now.Add(24 * time.Hour)) {
		t.Fatal("an idle recorder with unchanged counters reported again")
	}
	b := Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}
	r.add(b, Path{Mode: "direct"}, 100, true, now)
	if !r.idle(now.Add(flushInterval)) {
		t.Fatal("recorded bytes were reported before the batch interval")
	}
	if r.idle(now.Add(batchInterval + time.Second)) {
		t.Fatal("recorded bytes were not reported after the batch interval")
	}
	sink.mu.Lock()
	sink.fail = true
	sink.mu.Unlock()
	if err := r.Flush(context.Background()); err == nil {
		t.Fatal("offline delivery failure hidden")
	}
	if r.idle(now.Add(batchInterval + 2*time.Second)) {
		t.Fatal("undelivered bytes were not retried on the next flush")
	}
	sink.mu.Lock()
	sink.fail = false
	sink.mu.Unlock()
	if err := r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r.idle(time.Now().Add(24 * time.Hour)) {
		t.Fatal("delivered bytes were reported again")
	}
}

// A machine whose clock is 10 minutes ahead meters on the server's clock: the server refuses a report whose interval is
// in its future, and the recorder then resends the same refused batch forever (X-27).
func TestUsageIntervalsAreOnTheServerClock(t *testing.T) {
	sent := time.Now()
	serverclock.Observe(sent.Add(-10*time.Minute).UTC().Format(http.TimeFormat), sent, sent) // the machine's clock is 10 minutes ahead
	t.Cleanup(func() { serverclock.Observe(time.Now().UTC().Format(http.TimeFormat), time.Now(), time.Now()) })
	r := newTestRecorder(t, &testSink{})
	conn := r.Wrap(partialConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}, directly)
	_, _ = conn.Read(make([]byte, 8))
	r.settle(true)
	for _, value := range r.state.Counters {
		if value.Report.IntervalEnd.After(time.Now().Add(-9 * time.Minute)) {
			t.Fatalf("usage interval ends at %s: on this machine's clock, not the server's", value.Report.IntervalEnd)
		}
	}
	if len(r.state.Counters) == 0 {
		t.Fatal("nothing was metered")
	}
}
