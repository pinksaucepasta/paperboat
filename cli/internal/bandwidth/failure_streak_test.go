package bandwidth

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// Flow evidence that cannot be delivered, or that the server refuses, is lost: 1000 failed uploads are one report,
// the upload that gets through one recovery, and refused flows a report of their own (all were log lines only).
func TestFlowUploadFailuresAreReportedOncePerStreak(t *testing.T) {
	var failed, recovered int
	t.Cleanup(errorreport.Install(nil))
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.SourceFile != "flows_upload.go" {
			return
		}
		if f.Outcome == "success" {
			recovered++
		} else {
			failed++
		}
	}))
	advance := setFlowClock(t, minuteStart)
	sink := &flowSink{fail: true}
	r := openFlowRecorder(t, t.TempDir(), sink)
	defer r.Close(context.Background())
	r.Denied("acct", "ep", "exec", "", "scope", directly)
	advance(time.Minute) // the refusal's minute has passed: it is due
	for range 1000 {
		r.uploadFlows(context.Background(), time.Now())
	}
	if failed != 1 || recovered != 0 {
		t.Fatalf("1000 failed uploads: %d failures, %d recoveries reported; want 1 and 0", failed, recovered)
	}
	sink.mu.Lock()
	sink.fail, sink.reject = false, []int{0}
	sink.mu.Unlock()
	r.uploadFlows(context.Background(), time.Now()) // delivered, but its one flow refused: the streak goes on
	if failed != 2 || recovered != 0 {
		t.Fatalf("refused flows: %d failures, %d recoveries; want 2 and 0", failed, recovered)
	}
	for i := range 1000 {
		r.Denied("acct", "ep", "exec", "", "scope"+string(rune('a'+i%26)), directly)
		advance(time.Minute)
		r.uploadFlows(context.Background(), time.Now())
	}
	if failed != 2 || recovered != 0 {
		t.Fatalf("1000 refused uploads: %d failures, %d recoveries; want 2 and 0", failed, recovered)
	}
	sink.mu.Lock()
	sink.reject = nil
	sink.mu.Unlock()
	r.Denied("acct", "ep", "exec", "", "accepted", directly)
	advance(time.Minute)
	r.uploadFlows(context.Background(), time.Now())
	if failed != 2 || recovered != 1 {
		t.Fatalf("after an accepted upload: %d failures, %d recoveries; want 2 and 1", failed, recovered)
	}
}
