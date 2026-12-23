package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

type updateRecord struct {
	states             []string
	detail, reference  string
	backedUp, restored bool
	installed          bool
}

func fakeUpdate(record *updateRecord, verifyErr, installErr error) updateSteps {
	return updateSteps{
		report: func(state, detail, reference string) {
			record.states = append(record.states, state)
			if detail != "" {
				record.detail, record.reference = detail, reference
			}
		},
		download: func(context.Context) (string, error) { return "/bundle", nil },
		verify:   func(context.Context, string) error { return verifyErr },
		extract:  func(string) (string, error) { return "/pbh", nil },
		backup: func() (func() error, error) {
			record.backedUp = true
			return func() error { record.restored = true; return nil }, nil
		},
		install: func(context.Context, string) error { record.installed = true; return installErr },
	}
}

// An update reports every step; a new version that fails its health check is rolled back with the exact reason and
// a support reference; a release whose signature does not verify is refused before anything on the host changes.
func TestRunUpdateSucceedsRollsBackAndRefusesUnsigned(t *testing.T) {
	var ok updateRecord
	if err := runUpdate(context.Background(), fakeUpdate(&ok, nil, nil)); err != nil || strings.Join(ok.states, ",") != "downloading,verifying,swapping,checking,succeeded" || ok.restored {
		t.Fatalf("success: %v %+v", err, ok)
	}

	var unhealthy updateRecord
	err := runUpdate(context.Background(), fakeUpdate(&unhealthy, nil, errors.New("edge not ready in 120s")))
	if err == nil || !unhealthy.restored || unhealthy.states[len(unhealthy.states)-1] != "rolled_back" ||
		!strings.Contains(unhealthy.detail, "edge not ready in 120s") || !strings.HasPrefix(unhealthy.reference, "support_") {
		t.Fatalf("failed health check: %v %+v", err, unhealthy)
	}

	// A server install that failed after its new server took every request (exit servedExitCode) is not rolled back:
	// the previous files would make the service go back across post-deployment migrations.
	var served updateRecord
	err = runUpdate(context.Background(), fakeUpdate(&served, nil, fmt.Errorf("pbh install: %w: HTTPS late", errServed)))
	if err == nil || served.restored || served.states[len(served.states)-1] != "failed" || !strings.Contains(served.detail, "fix forward") {
		t.Fatalf("served: %v %+v", err, served)
	}

	var unsigned updateRecord
	err = runUpdate(context.Background(), fakeUpdate(&unsigned, errors.New("sha256 differs"), nil))
	if err == nil || unsigned.backedUp || unsigned.installed || unsigned.states[len(unsigned.states)-1] != "failed" || !strings.Contains(unsigned.detail, "signature") {
		t.Fatalf("unsigned release: %v %+v", err, unsigned)
	}
}

// A failed server request printed by pbh itself (not returned to main) names the reference the server answered under;
// an error that never reached the server has none to name.
func TestShownNamesTheAnsweredReference(t *testing.T) {
	refused := fmt.Errorf("report: %w", containers.ResponseError{Step: "report the update", Status: 502, SupportReference: "support_00000000-0000-4000-8000-000000000002"})
	if got := shown(refused); !strings.HasSuffix(got, "(support reference support_00000000-0000-4000-8000-000000000002)") {
		t.Fatalf("shown = %q", got)
	}
	if got := shown(errors.New("dial failed")); got != "dial failed" {
		t.Fatalf("shown = %q", got)
	}
}

// A failed update check prints once an hour, and the update-floor refusal is its own kind: a transient failure printed
// first must not hide it for the rest of the hour.
func TestCheckFailuresPrintOncePerKindPerHour(t *testing.T) {
	var f checkFailures
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	transient := errors.New("connection reset")
	floor := containers.ResponseError{Status: 426}
	for _, step := range []struct {
		after time.Duration
		err   error
		want  bool
	}{
		{0, transient, true},
		{time.Minute, transient, false},
		{5 * time.Minute, floor, true},
		{6 * time.Minute, floor, false},
		{59 * time.Minute, transient, false},
		{61 * time.Minute, transient, true},
		{66 * time.Minute, floor, true},
	} {
		if got := f.due(step.err, now.Add(step.after)); got != step.want {
			t.Fatalf("after %v, %v: due = %v, want %v", step.after, step.err, got, step.want)
		}
	}
}

// Only a machine Paperboat runs says how full it is; a self-hosted one is its owner's business.
func TestOnlyManagedMachinesReportUsage(t *testing.T) {
	for scope, want := range map[string]bool{"global": true, "customer": false, "": false} {
		dir := t.TempDir()
		if scope != "" {
			state := `{"version":1,"claim":{"scope_type":"` + scope + `"}}`
			if err := os.WriteFile(filepath.Join(dir, "selfhost.json"), []byte(state), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if usage := managedUsage(dir, &nodemetrics.HostSampler{}, io.Discard); (usage != nil) != want {
			t.Errorf("scope %q: usage %+v", scope, usage)
		}
	}
}
