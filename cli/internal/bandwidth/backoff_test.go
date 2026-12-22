package bandwidth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// scriptSink answers every usage report with usageErr and every flow upload with flowsErr (nil = accepted),
// counting the calls that reached it.
type scriptSink struct {
	mu                     sync.Mutex
	usageErr, flowsErr     error
	usageCalls, flowsCalls int
}

func (s *scriptSink) set(usage, flows error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usageErr, s.flowsErr = usage, flows
}

func (s *scriptSink) ReportNativeUsage(context.Context, []api.NativeUsageReport, int64, int64, bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usageCalls++
	return s.usageErr
}

func (s *scriptSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flowsCalls++
	return nativeflow.Receipt{}, s.flowsErr
}

// noJitter makes the back-off exact for the test: flushInterval doubling per failure, capped at batchInterval.
func noJitter(t *testing.T) {
	t.Helper()
	old := failureWait
	t.Cleanup(func() { failureWait = old })
	failureWait = func(n int) time.Duration { return min(flushInterval<<(max(n, 1)-1), batchInterval) }
}

// An upload as the flush loop drives it: due(now) is the loop's gate, run(now) the attempt, retryAt when the
// recorder will next let it through.
type upload struct {
	due     func(now time.Time) bool
	run     func(now time.Time)
	retryAt func() time.Time
}

func usageUpload(r *Recorder) upload {
	return upload{
		due:     func(now time.Time) bool { return !r.idle(now) },
		run:     func(time.Time) { _ = r.Flush(context.Background()) },
		retryAt: func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.usageRetryAt },
	}
}

func flowsUpload(r *Recorder) upload {
	return upload{
		due:     r.flowsDue,
		run:     func(now time.Time) { _ = r.flushFlows(context.Background(), now) },
		retryAt: func() time.Time { return r.flowsRetryAt },
	}
}

// failOnce attempts the upload at now (it must be due) and checks the gate afterwards: closed until `want` after the
// failure, open from then on. It returns that retry time, the next attempt's now.
func failOnce(t *testing.T, u upload, now time.Time, want time.Duration) time.Time {
	t.Helper()
	if !u.due(now) {
		t.Fatalf("attempt not due at its retry time")
	}
	u.run(now)
	retry := u.retryAt()
	if wait := time.Until(retry); wait > want || wait < want-time.Second {
		t.Fatalf("next try in %v, want %v", wait, want)
	}
	if u.due(retry.Add(-time.Millisecond)) || !u.due(retry) {
		t.Fatalf("gate not closed until %v after the failure", want)
	}
	return retry
}

// schedule runs n failed attempts back to back at their retry times; the k-th failure in a row (counting from
// first) waits flushInterval doubling per failure, never above batchInterval. It returns the last retry time.
func schedule(t *testing.T, u upload, first, n int) time.Time {
	t.Helper()
	now := time.Now()
	for i := range n {
		now = failOnce(t, u, now, min(flushInterval<<(first+i-1), batchInterval))
	}
	return now
}

var refusals = []error{
	&api.APIError{Status: http.StatusNotFound, Code: "not_found"},
	&api.APIError{Status: http.StatusInternalServerError, Code: "internal"},
	errors.New("dial tcp: connection refused"),
	&api.APIError{Status: http.StatusUnauthorized, Code: "unauthorized"},
}

func TestUsageReportBacksOffAfterAnyFailure(t *testing.T) {
	for _, failure := range refusals {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			noJitter(t)
			sink := &scriptSink{usageErr: failure}
			r := openFlowRecorder(t, t.TempDir(), sink)
			defer r.Close(context.Background())
			u := usageUpload(r)
			retry := schedule(t, u, 1, 8) // 10 s, 20 s, 40 s, 80 s, 160 s, then the 5 min cap three times
			// One success resets the schedule: the next failure is retried after the first (short) gap again.
			sink.set(nil, nil)
			u.run(retry)
			if r.usageFailures != 0 || !u.retryAt().IsZero() {
				t.Fatalf("success kept the back-off: %d failures, retry at %v", r.usageFailures, u.retryAt())
			}
			sink.set(failure, nil)
			r.add(Binding{}, Path{Mode: "direct"}, 5, true, time.Now())
			r.mu.Lock()
			r.reported = r.reported.Add(-batchInterval) // the batching window of the success has passed
			r.mu.Unlock()
			schedule(t, u, 1, 3)
		})
	}
}

func TestFlowUploadBacksOffAfterAnyFailure(t *testing.T) {
	for _, failure := range refusals {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			noJitter(t)
			advance := setFlowClock(t, minuteStart)
			sink := &scriptSink{flowsErr: failure}
			r := openFlowRecorder(t, t.TempDir(), sink)
			defer r.Close(context.Background())
			r.Denied("acct", "ep_1", "exec", "", "scope", directly)
			advance(2 * time.Minute)
			u := flowsUpload(r)
			retry := schedule(t, u, 1, 8)
			if !r.flowsDirty() {
				t.Fatal("a failed upload dropped the queued flows")
			}
			sink.set(nil, nil)
			u.run(retry)
			if r.flowsFailures != 0 || !u.retryAt().IsZero() || r.flowsDirty() {
				t.Fatalf("success kept the back-off: %d failures, retry at %v", r.flowsFailures, u.retryAt())
			}
			sink.set(nil, failure)
			r.Denied("acct", "ep_2", "exec", "", "scope", directly)
			advance(2 * time.Minute)
			r.flowsSent = time.Time{} // the batching window of the success has passed
			schedule(t, u, 1, 3)
		})
	}
}

// A Retry-After longer than the back-off wins; the failure after it is back on the back-off (the second one).
func TestRetryAfterLongerThanBackoffWins(t *testing.T) {
	noJitter(t)
	advance := setFlowClock(t, minuteStart)
	slow := &api.APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", RetryAfter: 120 * time.Second}
	for name, newUpload := range map[string]func(*Recorder) upload{"usage": usageUpload, "flows": flowsUpload} {
		t.Run(name, func(t *testing.T) {
			sink := &scriptSink{usageErr: slow, flowsErr: slow}
			r := openFlowRecorder(t, t.TempDir(), sink)
			defer r.Close(context.Background())
			r.Denied("acct", "ep_1", "exec", "", "scope", directly)
			advance(2 * time.Minute)
			u := newUpload(r)
			retry := failOnce(t, u, time.Now(), 120*time.Second)
			sink.set(&api.APIError{Status: http.StatusInternalServerError}, &api.APIError{Status: http.StatusInternalServerError})
			failOnce(t, u, retry, 2*flushInterval)
		})
	}
}

// The usage report and the flow upload keep their own failure counts: a failing report does not slow the flows.
func TestUploadsBackOffIndependently(t *testing.T) {
	noJitter(t)
	advance := setFlowClock(t, minuteStart)
	sink := &scriptSink{usageErr: errors.New("dial tcp: connection refused")}
	r := openFlowRecorder(t, t.TempDir(), sink)
	defer r.Close(context.Background())
	usage, flows := usageUpload(r), flowsUpload(r)
	now := time.Now()
	for k := range 5 {
		now = failOnce(t, usage, now, min(flushInterval<<k, batchInterval))
		// Just before the report's retry time its gate is closed, and a fresh flow is still sent at once.
		r.Denied("acct", fmt.Sprintf("ep_%d", k), "exec", "", "scope", directly)
		advance(2 * time.Minute)
		r.flowsSent = time.Time{}
		early := now.Add(-time.Millisecond)
		if usage.due(early) || !flows.due(early) {
			t.Fatalf("round %d: usage due %v, flows due %v", k, usage.due(early), flows.due(early))
		}
		flows.run(early)
		if r.flowsFailures != 0 || r.flowsDirty() {
			t.Fatalf("round %d: flows failures %d, still dirty %v", k, r.flowsFailures, r.flowsDirty())
		}
	}
	if r.usageFailures != 5 || sink.flowsCalls != 5 {
		t.Fatalf("usage failures %d, flow uploads %d", r.usageFailures, sink.flowsCalls)
	}
}
