package recordingcontrol

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// A policy this machine cannot fetch (recordings follow a stale policy) or whose key does not follow the pinned one
// (this machine does not record) is reported once per failure streak, its end once; both used to be log lines only.
func TestRecordingPolicyFailuresAreReportedOncePerStreak(t *testing.T) {
	var failed, recovered int
	t.Cleanup(errorreport.Install(nil))
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.SourceFile != "controller.go" {
			return
		}
		if f.Outcome == "success" {
			recovered++
		} else {
			failed++
		}
	}))
	first := newKey(t, "team_1", 1, nil)
	controller, _ := testController(t, policyWith(1, first.key), &fakeSessions{})
	var answer func() (wire.Policies, error)
	controller.config.Fetch = func(context.Context) (wire.Policies, error) { return answer() }

	answer = func() (wire.Policies, error) { return wire.Policies{}, errors.New("policy unavailable") }
	controller.config.Events = fakeEvents{healthy: true}
	for range 1000 {
		controller.refreshPolicy(t.Context())
	}
	if !controller.pollDue() {
		t.Fatal("a failed fetch is not repeated while events are healthy: no event announces it again")
	}
	if failed != 1 || recovered != 0 {
		t.Fatalf("1000 failed fetches: %d failures, %d recoveries reported; want 1 and 0", failed, recovered)
	}
	answer = func() (wire.Policies, error) { return policies(policyWith(2, first.key)), nil }
	controller.refreshPolicy(t.Context())
	controller.refreshPolicy(t.Context())
	if controller.pollDue() {
		t.Fatal("the policy is polled although it is current and events are healthy")
	}
	if failed != 1 || recovered != 1 {
		t.Fatalf("after a fetch got through: %d failures, %d recoveries; want 1 and 1", failed, recovered)
	}

	swapped := newKey(t, "team_1", 1, nil)
	answer = func() (wire.Policies, error) { return policies(policyWith(3, swapped.key)), nil }
	for range 1000 {
		controller.refreshPolicy(t.Context())
	}
	if failed != 2 || recovered != 1 {
		t.Fatalf("1000 unverified keys: %d failures, %d recoveries; want 2 and 1", failed, recovered)
	}
}
