package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Restores main 15fc66e584 TestUpdateStatusPendingTransactionReportsTargetWithoutOfferingAnotherUpdate: while the
// new version is being confirmed, status names it and does not offer an update (the signed release is that same
// version, so a naive "available" would invite a second install).
func TestUpdateStatusPendingTransactionReportsTargetWithoutOfferingAnotherUpdate(t *testing.T) {
	fake := &fakeUpdateAdmin{state: `{"version":"2026.10.08.35","available":"2026.10.08.36","supported":true,
		"pending":{"from":"2026.10.08.35","to":"2026.10.08.36"}}`}
	fake.install(t)
	code, stdout, stderr := runUpdateCLI(t, "status")
	if code != 0 || !strings.Contains(stdout, "Update: 2026.10.08.36 installed, confirming it is healthy") ||
		strings.Contains(stdout, "Update available") || strings.Contains(stdout, "run pb update") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// Restores main 15fc66e584 TestUpdateStatusPreservesWindowsActivationState: a pending activation and a failed one are
// told apart. The pending line wins while the new version is confirmed; a failed last update is shown, with its
// reason, when nothing is pending, and both are kept in the JSON.
func TestUpdateStatusPreservesWindowsActivationState(t *testing.T) {
	const last = `"last":{"result":"failed","from":"2026.08.27.46","to":"2026.08.27.50","error":"activation_failed"}`
	fake := &fakeUpdateAdmin{state: `{"version":"2026.08.27.46","supported":true,"pending":{"from":"2026.08.27.46","to":"2026.08.27.50"},` + last + `}`}
	fake.install(t)
	code, stdout, stderr := runUpdateCLI(t, "status")
	if code != 0 || !strings.Contains(stdout, "Update: 2026.08.27.50 installed, confirming it is healthy") {
		t.Fatalf("pending: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, _ = runUpdateCLI(t, "status", "--json")
	var value struct {
		Data adminUpdateStatus `json:"data"`
	}
	if code != 0 || json.Unmarshal([]byte(stdout), &value) != nil || !value.Data.ActivationPending || value.Data.PendingVersion != "2026.08.27.50" || value.Data.ActivationFailure != "failed: activation_failed" {
		t.Fatalf("pending json: code=%d %q", code, stdout)
	}

	fake = &fakeUpdateAdmin{state: `{"version":"2026.08.27.46","supported":true,` + last + `}`}
	fake.install(t)
	code, stdout, stderr = runUpdateCLI(t, "status")
	if code != 0 || strings.Contains(stdout, "confirming") || !strings.Contains(stdout, "Last update: failed: activation_failed") {
		t.Fatalf("failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// Restores main 15fc66e584 TestUpdateStatusShowsAFinishThatIsBeingRetriedOrGaveUp: an installed update whose last step
// is not done is never "Up to date", and one that gave up or was rolled back says what to run.
func TestUpdateStatusShowsAFinishThatIsBeingRetriedOrGaveUp(t *testing.T) {
	for name, test := range map[string]struct {
		state string
		want  []string
		not   []string
	}{
		"still finishing": {
			`{"version":"2026.11.09.1","supported":true,"pending":{"from":"2026.11.09.1","to":"2026.11.09.2"}}`,
			[]string{"2026.11.09.2 installed, confirming it is healthy"}, []string{"Up to date"},
		},
		"gave up": {
			`{"version":"2026.11.09.1","supported":true,"last":{"result":"failed","from":"2026.11.09.1","to":"2026.11.09.2","error":"commit_failed"}}`,
			[]string{"Last update: failed: commit_failed", "run `pb update` to try again"}, []string{"confirming"},
		},
		"rolled back": {
			`{"version":"2026.11.09.1","supported":true,"last":{"result":"rolled_back","from":"2026.11.09.1","to":"2026.11.09.2","error":"release_revoked"}}`,
			[]string{"Last update: rolled_back: release_revoked", "run `pb update` to try again"}, []string{"confirming"},
		},
	} {
		fake := &fakeUpdateAdmin{state: test.state}
		fake.install(t)
		code, stdout, stderr := runUpdateCLI(t, "status")
		if code != 0 {
			t.Errorf("%s: code=%d stderr=%q", name, code, stderr)
		}
		for _, want := range test.want {
			if !strings.Contains(stdout, want) {
				t.Errorf("%s: %q lacks %q", name, stdout, want)
			}
		}
		for _, not := range test.not {
			if strings.Contains(stdout, not) {
				t.Errorf("%s: %q must not say %q", name, stdout, not)
			}
		}
	}
}
