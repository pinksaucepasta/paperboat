//go:build windows

package rootupdate

import (
	"context"
	"encoding/json"
	"testing"
)

// A version this machine marked bad is refused to the automatic updater, but a manual update installs
// it.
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
