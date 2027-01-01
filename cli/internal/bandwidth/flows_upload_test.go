package bandwidth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// flowSink records flow batches; reject names indices refused in every batch, fail refuses the POST.
type flowSink struct {
	mu      sync.Mutex
	fail    bool
	reject  []int
	batches []nativeflow.Batch
	usage   int
}

func (s *flowSink) ReportNativeFlows(_ context.Context, batch nativeflow.Batch) (nativeflow.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return nativeflow.Receipt{}, errors.New("503")
	}
	s.batches = append(s.batches, batch)
	return nativeflow.Receipt{Rejected: s.reject}, nil
}

func (s *flowSink) ReportNativeUsage(context.Context, []api.NativeUsageReport, int64, int64, bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usage++
	return nil
}

func openFlowRecorder(t *testing.T, dir string, sink Sink) *Recorder {
	t.Helper()
	r, err := Open(filepath.Join(dir, "usage.json"), sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The flow log lives in its own 0600 file next to the usage state, never inside it, and comes back on the next open.
func TestFlowStatePersistsInItsOwnFile(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	dir := t.TempDir()
	r := openFlowRecorder(t, dir, &flowSink{})
	r.Denied("acct", "ep", "terminal", "", "scope", directly)
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "usage-flows.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("flow state mode %v", info.Mode())
	}
	usage, _ := os.ReadFile(filepath.Join(dir, "usage.json"))
	if bytes.Contains(usage, []byte("terminal")) {
		t.Fatal("the usage state holds flows")
	}
	reopened := openFlowRecorder(t, dir, &flowSink{})
	defer reopened.Close(context.Background())
	advance(2 * time.Minute)
	if flows, _, _ := pending(t, reopened); len(flows) != 1 || flows[0].Reason != "scope" {
		t.Fatalf("reopened flows %+v", flows)
	}
	// hostd and the carrier keep their usage files side by side: each has its own flow file, never the other's.
	carrier, err := Open(filepath.Join(dir, "carrier-0-usage.json"), &flowSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := carrier.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if flows, _, _ := pending(t, reopened); len(flows) != 1 {
		t.Fatalf("the carrier's flow file replaced hostd's: %+v", flows)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "carrier-0-usage-flows.json")); err != nil || bytes.Contains(body, []byte("scope")) {
		t.Fatalf("carrier flow file %s, %v", body, err)
	}
}

// A failing upload does not rewrite an unchanged flow file every tick, and a failed save is not an upload that got
// through: the next tick saves again.
func TestFlowStateWrittenOnlyWhenChanged(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	dir := t.TempDir()
	sink := &flowSink{fail: true}
	r := openFlowRecorder(t, dir, sink)
	defer r.Close(context.Background())
	r.Denied("acct", "ep", "terminal", "", "scope", directly)
	advance(deniedSpan) // the refusal's row is final: it leaves the file once sent
	path := flowStatePath(filepath.Join(dir, "usage.json"))
	if err := r.flushFlows(context.Background(), minuteStart); err == nil {
		t.Fatal("a failed POST reported success")
	}
	if err := os.WriteFile(path, []byte("marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.flushFlows(context.Background(), minuteStart); err == nil {
		t.Fatal("a failed POST reported success")
	}
	if body, _ := os.ReadFile(path); string(body) != "marker" {
		t.Fatalf("an unchanged flow log was rewritten: %q", body)
	}
	// The save fails (the path is a directory): the upload got through, but flowsSent does not move.
	sink.mu.Lock()
	sink.fail = false
	sink.mu.Unlock()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.flushFlows(context.Background(), minuteStart.Add(time.Minute)); err == nil || !r.flowsSent.IsZero() {
		t.Fatalf("a failed save: err %v, flowsSent %v", err, r.flowsSent)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// A corrupt or oversized flow file never stops the recorder: it starts with an empty log counted as dropped, and the
// usage state is untouched.
func TestFlowStateUnreadableStartsEmpty(t *testing.T) {
	for name, body := range map[string][]byte{"corrupt": []byte("{"), "oversized": bytes.Repeat([]byte(" "), maxFlowStateBytes+1)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(flowStatePath(filepath.Join(dir, "usage.json")), body, 0o600); err != nil {
				t.Fatal(err)
			}
			r := openFlowRecorder(t, dir, &flowSink{})
			defer r.Close(context.Background())
			if flows, dropped, _ := pending(t, r); len(flows) != 0 || dropped != 1 {
				t.Fatalf("flows %+v dropped %d", flows, dropped)
			}
			if r.Snapshot().Incomplete {
				t.Fatal("a bad flow file marked usage incomplete")
			}
		})
	}
}

// An over-cap log is not written; the last good file stays.
func TestFlowStateOverCapIsNotWritten(t *testing.T) {
	setFlowClock(t, minuteStart)
	dir := t.TempDir()
	r := openFlowRecorder(t, dir, &flowSink{})
	defer r.Close(context.Background())
	if err := r.persistFlows(); err != nil {
		t.Fatal(err)
	}
	long := string(bytes.Repeat([]byte("x"), 6000))
	for i := range maxDeniedBuckets {
		r.Denied("acct", fmt.Sprintf("ep_%d_%s", i, long), "exec", "", "scope", directly)
	}
	if err := r.persistFlows(); err == nil {
		t.Fatal("an over-cap flow log was written")
	}
	if body, _ := os.ReadFile(flowStatePath(filepath.Join(dir, "usage.json"))); len(body) > maxFlowStateBytes {
		t.Fatalf("flow file is %d bytes", len(body))
	}
}

// Uploads go out in batches of MaxFlows; the receipt drops accepted and refused flows; a failed POST keeps them.
func TestFlowUploadBatchesReceiptAndRetry(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	sink := &flowSink{fail: true, reject: []int{0}}
	r := openFlowRecorder(t, t.TempDir(), sink)
	defer r.Close(context.Background())
	for i := range nativeflow.MaxFlows + 44 {
		r.Denied("acct", fmt.Sprintf("ep_%d", i), "exec", "", "scope", directly)
	}
	advance(2 * time.Minute)
	now := time.Now()
	if !r.flowsDue(now) {
		t.Fatal("a first upload is not due")
	}
	if err := r.flushFlows(context.Background(), now); err == nil || !r.flowsDirty() || !r.flowsSent.IsZero() {
		t.Fatalf("failed upload: err %v dirty %v", err, r.flowsDirty())
	}
	sink.mu.Lock()
	sink.fail = false
	sink.mu.Unlock()
	if err := r.flushFlows(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if len(sink.batches) != 2 || len(sink.batches[0].Flows) != nativeflow.MaxFlows || len(sink.batches[1].Flows) != 44 {
		t.Fatalf("batches %d", len(sink.batches))
	}
	if r.flowsDirty() || r.flowsDue(now.Add(batchInterval)) {
		t.Fatal("delivered flows still pending")
	}
	r.Denied("acct", "ep_late", "exec", "", "scope", directly)
	advance(2 * time.Minute)
	if r.flowsDue(now.Add(time.Minute)) || !r.flowsDue(now.Add(batchInterval)) {
		t.Fatal("the next upload is not spaced by batchInterval")
	}
}

// The usage report never waits on, or fails with, the flow log.
func TestUsageReportUnaffectedByFlowFailure(t *testing.T) {
	setFlowClock(t, minuteStart)
	sink := &flowSink{fail: true}
	r := openFlowRecorder(t, t.TempDir(), sink)
	defer r.Close(context.Background())
	r.Denied("acct", "ep", "exec", "", "scope", directly)
	r.uploadFlows(context.Background(), time.Now())
	if err := r.Flush(context.Background()); err != nil || sink.usage != 1 {
		t.Fatalf("usage flush: %v, reports %d", err, sink.usage)
	}
}

// refusingSink answers every upload as the server's per-machine limit does: 429 rate_limited with Retry-After.
type refusingSink struct{ wait time.Duration }

func (s refusingSink) refusal() error {
	return &api.APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", RetryAfter: s.wait}
}

func (s refusingSink) ReportNativeUsage(context.Context, []api.NativeUsageReport, int64, int64, bool) error {
	return s.refusal()
}

func (s refusingSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	return nativeflow.Receipt{}, s.refusal()
}

// A 429 with Retry-After holds the next usage report and the next flow upload until it has passed, instead of
// retrying on every 10 s tick; a Retry-After longer than batchInterval holds them only for batchInterval.
func TestUploadsWaitOutRetryAfter(t *testing.T) {
	for _, tc := range []struct{ retryAfter, held time.Duration }{{30 * time.Second, 30 * time.Second}, {time.Hour, batchInterval}} {
		advance := setFlowClock(t, minuteStart)
		r := openFlowRecorder(t, t.TempDir(), refusingSink{wait: tc.retryAfter})
		if err := r.Flush(context.Background()); err == nil {
			t.Fatal("refused report hidden")
		}
		if now := time.Now(); !r.idle(now.Add(flushInterval)) || !r.idle(now.Add(tc.held-time.Second)) {
			t.Fatalf("Retry-After %v: the report was retried before %v", tc.retryAfter, tc.held)
		}
		if r.idle(time.Now().Add(tc.held + time.Second)) {
			t.Fatalf("Retry-After %v: the report was not retried after %v", tc.retryAfter, tc.held)
		}
		r.Denied("acct", "ep_1", "exec", "", "scope", directly)
		advance(2 * time.Minute)
		now := time.Now()
		if err := r.flushFlows(context.Background(), now); err == nil {
			t.Fatal("refused flow upload hidden")
		}
		if r.flowsDue(now.Add(flushInterval)) || r.flowsDue(now.Add(tc.held-time.Second)) || !r.flowsDue(time.Now().Add(tc.held+time.Second)) {
			t.Fatalf("Retry-After %v: flow upload not held for exactly %v", tc.retryAfter, tc.held)
		}
		_ = r.Close(context.Background())
	}
}
