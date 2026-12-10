package errorreport

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

// polled sends n requests through the real reporter and owned transport; status picks each answer.
func polled(t *testing.T, r *Reporter, operation string, n int, status func(i int) int) {
	t.Helper()
	restore := Install(r)
	defer restore()
	for i := 0; i < n; i++ {
		code := status(i)
		transport := TransportOperation(referenceRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}), "https://control.example", operation)
		req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://control.example/v1/poll", nil)
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
}

type sent struct {
	logs, traces, count map[string]int // by outcome
}

func collect(r *Reporter, transport *sentry.MockTransport) sent {
	r.client.Flush(time.Second)
	s := sent{map[string]int{}, map[string]int{}, map[string]int{}}
	for _, e := range transport.Events() {
		if e.Type == "transaction" {
			s.traces[e.Tags["outcome"]]++
		}
		for _, l := range e.Logs {
			if l.Body == "paperboat.operation" {
				s.logs[l.Attributes["outcome"].AsString()]++
			}
		}
		for _, m := range e.Metrics {
			if m.Name == "paperboat.operation.count" {
				s.count[m.Attributes["outcome"].AsString()]++
			}
		}
	}
	return s
}

// A routine poll that succeeds is exported 1 in 10, a failure always, and the first success after it.
func TestRoutineSuccessLogsAndTracesAreSampledFailuresAreNot(t *testing.T) {
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	defer r.Flush(context.Background())
	polled(t, r, "machine_control", 1, func(int) int { return 500 })
	polled(t, r, "machine_control", 1, func(int) int { return 200 }) // recovery: always sent
	polled(t, r, "machine_control", 100, func(int) int { return 200 })
	got := collect(r, transport)
	if got.logs["success"] != 1+10 || got.traces["success"] != 1+10 {
		t.Fatalf("success logs=%d traces=%d, want 11 each (recovery + 1 in 10 of 100)", got.logs["success"], got.traces["success"])
	}
	if got.logs["failed"] < 1 || got.traces["failed"] != 1 {
		t.Fatalf("failure logs=%d traces=%d, want it exported", got.logs["failed"], got.traces["failed"])
	}
}

// Sampling drops logs and traces only: every operation is still counted.
func TestRoutineSamplingKeepsEveryCount(t *testing.T) {
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	defer r.Flush(context.Background())
	polled(t, r, "machine_events", 15, func(int) int { return 200 }) // 30 metric items, inside the 32/min budget
	got := collect(r, transport)
	if got.count["success"] != 15 || got.logs["success"] != 2 || got.traces["success"] != 2 {
		t.Fatalf("count=%d logs=%d traces=%d, want 15, 2, 2", got.count["success"], got.logs["success"], got.traces["success"])
	}
}

// Before the change every success was exported (up to the admission budget): this is the fail-before.
func TestRoutineSamplingEveryOneSendsEverySuccess(t *testing.T) {
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	defer r.Flush(context.Background())
	r.sampling.every = 1
	polled(t, r, "config_sync", 40, func(int) int { return 200 })
	got := collect(r, transport)
	if got.logs["success"] != 40 || got.traces["success"] != 40 {
		t.Fatalf("logs=%d traces=%d, want all 40", got.logs["success"], got.traces["success"])
	}
}

// A failure after sampled-out successes is sent, rejected and 5xx alike, and so is the success that follows.
func TestFailureAfterSuccessesIsAlwaysSent(t *testing.T) {
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	defer r.Flush(context.Background())
	statuses := []int{200, 200, 200, 200, 200, 200, 200, 404, 200, 200, 503, 200, 200}
	polled(t, r, "revocation_refresh", len(statuses), func(i int) int { return statuses[i] })
	got := collect(r, transport)
	if got.traces["rejected"] != 1 || got.traces["failed"] != 1 {
		t.Fatalf("traces %v, want the 404 and the 503 exported", got.traces)
	}
	// success #1 (first), the success after the 404, the success after the 503.
	if got.traces["success"] != 3 || got.logs["success"] != 3 {
		t.Fatalf("success traces=%d logs=%d, want 3 (first + two recoveries)", got.traces["success"], got.logs["success"])
	}
}

// Interactive commands and lifecycle events go through Start/Observe, not the routine path: never sampled.
func TestInteractiveCommandsAreNotSampled(t *testing.T) {
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	defer r.Flush(context.Background())
	for i := 0; i < 30; i++ {
		_, end := r.Start(context.Background(), "paperboat-cli", "ssh")
		end("success")
	}
	got := collect(r, transport)
	if got.logs["success"] != 30 {
		t.Fatalf("command logs=%d, want 30", got.logs["success"])
	}
}

func TestSuccessSampleEveryEnvironment(t *testing.T) {
	for _, test := range []struct {
		value string
		want  uint64
		ok    bool
	}{{"", DefaultSuccessSampleEvery, true}, {"1", 1, true}, {"25", 25, true}, {"0", 0, false}, {"-3", 0, false}, {"x", 0, false}, {"2.5", 0, false}} {
		t.Setenv("PB_SENTRY_SUCCESS_SAMPLE_EVERY", test.value)
		got, ok := successSampleEvery()
		if ok != test.ok || (ok && got != test.want) {
			t.Errorf("%q: got %d,%v want %d,%v", test.value, got, ok, test.want, test.ok)
		}
	}
	if DefaultSuccessSampleEvery != 10 {
		t.Fatal("default is 1 in 10")
	}
}

func TestSuccessSampleEveryAppliesFromEnvironment(t *testing.T) {
	t.Setenv("PB_SENTRY_ENABLED", "true")
	t.Setenv("PB_SENTRY_DSN", "https://public@example.invalid/1")
	t.Setenv("PB_SENTRY_RELEASE", "test")
	t.Setenv("PB_SENTRY_SUCCESS_SAMPLE_EVERY", "3")
	r := FromEnvironment()
	defer r.Flush(context.Background())
	if r.sampling.every != 3 {
		t.Fatalf("every=%d", r.sampling.every)
	}
	t.Setenv("PB_SENTRY_SUCCESS_SAMPLE_EVERY", "0")
	bad := FromEnvironment()
	defer bad.Flush(context.Background())
	if bad.Enabled() {
		t.Fatal("invalid sample setting enabled the exporter")
	}
}
