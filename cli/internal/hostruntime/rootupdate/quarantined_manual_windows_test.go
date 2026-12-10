//go:build windows

package rootupdate

import (
	"context"
	"encoding/json"
	"testing"
)

// Restores main 15fc66e584 TestWindowsQuarantinedReleaseRetriedManually
// (updated/update_parity_windows_test.go:17), whose behaviour is: a release rolled back on this machine is
// refused to automatic updates (windowsReleaseQuarantined(root, false) -> ErrQuarantined) but an explicit
// manual update retries it (windowsReleaseQuarantined(root, true) -> nil), as on unix. The updated package
// and its release_quarantined code are gone on the tip (deleted by l9/wDEL2); the successor owner is
// rootupdate: isBad (rootupdate.go:414, state.go:147) is consulted only in automaticCheck, never in the
// manual Now (rootupdate.go:512). So a version this machine marked bad refuses the automatic check (no
// fetch, binary untouched) and a manual Now installs it anyway.
func TestWindowsQuarantinedReleaseRetriedManually(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	if err := markBad(newVersion); err != nil {
		t.Fatal(err)
	}
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || result.Updated || h.source.fetches() != 0 || h.read(h.binary) != "old binary" {
		t.Fatalf("automatic retry of a bad version: result %+v, fetches %d, err %v", result, h.source.fetches(), err)
	}
	raw, err := New(h.deps).Now(context.Background())
	if err != nil {
		t.Fatalf("manual retry of a quarantined release refused: %v", err)
	}
	var outcome Outcome
	if err := json.Unmarshal(raw, &outcome); err != nil || outcome.Result != "restarting" || outcome.To != newVersion {
		t.Fatalf("outcome %s, %v", raw, err)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("manual retry did not install: binary = %q", got)
	}
	h.waitExit()
}
