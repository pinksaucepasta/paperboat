package errorreport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// tracing reports whether an operation started now gets a span, and the span's tag.
func tracing(r *Reporter) (bool, string) {
	ctx, end := r.Start(supportref.WithContext(context.Background(), supportref.New()), "paperboat-cli", "login")
	defer end("success")
	span := sentry.SpanFromContext(ctx)
	if span == nil {
		return false, ""
	}
	return span.Sampled == sentry.SampledTrue, span.Tags["bugreport_reference"]
}

func newRecordingReporter(t *testing.T) *Reporter {
	t.Helper()
	t.Setenv(localtestroot.EnvName, t.TempDir())
	recordingState.Lock()
	recordingState.checked, recordingState.reference = time.Time{}, ""
	recordingState.Unlock()
	r := newSignalReporter("https://public@example.invalid/1", "test-release", sentry.NewHTTPTransport(), true, true, DefaultTracesSampleRate)
	t.Cleanup(func() { r.Flush(context.Background()) })
	return r
}

func TestRecordingTracesOnlyInsideTheWindow(t *testing.T) {
	r := newRecordingReporter(t)
	if on, _ := tracing(r); on {
		t.Fatal("traced at the fleet default before any recording")
	}
	reference := supportref.New()
	stop := StartRecording(reference)
	if on, tag := tracing(r); !on || tag != reference {
		t.Fatalf("not traced at 100%% inside the window: sampled=%v tag=%q", on, tag)
	}
	stop()
	stop() // closing twice is safe
	if on, _ := tracing(r); on {
		t.Fatal("still tracing after the recording ended")
	}
	if _, err := os.Stat(recordingLeasePath()); !os.IsNotExist(err) {
		t.Fatalf("lease file left behind: %v", err)
	}
}

// A pb that is killed or crashes never removes the lease: it must lapse by itself, and a lease that claims far
// more than the window must be ignored.
func TestRecordingLeaseLapsesAfterACrash(t *testing.T) {
	r := newRecordingReporter(t)
	for name, expires := range map[string]time.Time{"expired": time.Now().Add(-time.Second), "implausibly long": time.Now().Add(time.Hour)} {
		raw, _ := json.Marshal(recordingLease{Reference: supportref.New(), Expires: expires})
		if err := os.MkdirAll(filepath.Dir(recordingLeasePath()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordingLeasePath(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		recordingState.Lock()
		recordingState.checked = time.Time{}
		recordingState.Unlock()
		if on, _ := tracing(r); on {
			t.Fatalf("%s lease still traces", name)
		}
	}
	os.Remove(recordingLeasePath())
}

func TestRecordingIgnoresABadReferenceAndKeepsTheCap(t *testing.T) {
	r := newRecordingReporter(t)
	stop := StartRecording("not a reference")
	defer stop()
	if _, err := os.Stat(recordingLeasePath()); err == nil {
		t.Fatal("a window opened for an invalid reference")
	}
	defer StartRecording(supportref.New())()
	traced := 0
	for range 500 {
		if on, _ := tracing(r); on {
			traced++
		}
	}
	if traced == 0 || traced > 120 {
		t.Fatalf("spans in one minute inside the window = %d, want 1..120", traced)
	}
}

// A recording longer than the lease's lifetime keeps tracing only because pb renews the lease.
func TestRecordingLeaseIsRenewedWhileRecording(t *testing.T) {
	r := newRecordingReporter(t)
	ttl, renew, read := recordingLeaseTTL, recordingRenewEvery, recordingReadEvery
	recordingLeaseTTL, recordingRenewEvery, recordingReadEvery = 400*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond
	defer func() { recordingLeaseTTL, recordingRenewEvery, recordingReadEvery = ttl, renew, read }()
	stop := StartRecording(supportref.New())
	defer stop()
	time.Sleep(3 * recordingLeaseTTL)
	if on, _ := tracing(r); !on {
		t.Fatal("tracing stopped while pb was still recording")
	}
	stop()
	time.Sleep(2 * recordingReadEvery)
	if on, _ := tracing(r); on {
		t.Fatal("tracing continued after the recording ended")
	}
}

// The tag that links a trace to its bug report survives sanitising; anything else in that tag does not.
func TestRecordingTagSurvivesSanitizing(t *testing.T) {
	reference := supportref.New()
	kept := sanitizeTransaction(&sentry.Event{Tags: map[string]string{"bugreport_reference": reference}}, nil)
	dropped := sanitizeTransaction(&sentry.Event{Tags: map[string]string{"bugreport_reference": "/home/someone/secret"}}, nil)
	if kept.Tags["bugreport_reference"] != reference || dropped.Tags["bugreport_reference"] != "" {
		t.Fatalf("kept=%v dropped=%v", kept.Tags, dropped.Tags)
	}
}
