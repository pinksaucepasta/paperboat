package rootupdate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// Restored from main 15fc66e584 (updated/automatic_optout_windows_test.go, automatic_handoff_windows_test.go): an
// opt-out made while an automatic update waits for a busy machine wins; the settings are read again before the
// install. Each case changes the settings from the busy probe, i.e. during waitIdle.
func TestAutomaticRechecksSettingsAfterBusyWait(t *testing.T) {
	for _, tc := range []struct {
		name     string
		saved    autoupdate.Preferences
		installs bool
	}{
		{"switched off", autoupdate.DefaultPreferences(false), false},
		{"retimed", autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: true, LocalTime: "03:30"}, false},
		{"saved unchanged", autoupdate.DefaultPreferences(true), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := setup(t, oldVersion)
			automaticReady(t, oldVersion)
			h.deps.BusyLimit = time.Minute
			probes := 0
			h.deps.Busy = func(context.Context) (bool, string, error) {
				probes++
				if probes == 1 {
					if err := SaveSettings(tc.saved); err != nil {
						t.Error(err)
					}
				}
				return probes < 3, "ssh stream", nil
			}
			updater := New(h.deps)
			current.Store(updater) // SaveSettings anchors the window through the running updater
			t.Cleanup(func() { current.Store(nil) })
			result, err := updater.automaticCheck(context.Background())
			if err != nil || result.Updated != tc.installs || result.Deferred || probes != 3 {
				t.Fatalf("result %+v, %v, probes %d", result, err, probes)
			}
			if tc.installs {
				h.waitExit()
				return
			}
			if h.source.fetches() != 0 || h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) {
				t.Fatalf("installed after the settings changed: fetches %d", h.source.fetches())
			}
			if last, _ := readLast(); last != nil {
				t.Fatalf("a cancelled automatic update recorded %+v", last)
			}
			state, err := autoupdate.LoadMaintenanceState(updatePath(maintenanceName))
			if err != nil || state.Pending {
				t.Fatalf("window left pending: %+v, %v", state, err)
			}
		})
	}
}

// `pb update` is the user's own request: automatic updates being off never blocks it.
func TestManualUpdateIgnoresAutomaticOptOut(t *testing.T) {
	h := setup(t, oldVersion)
	if err := SaveSettings(autoupdate.DefaultPreferences(false)); err != nil {
		t.Fatal(err)
	}
	raw, err := New(h.deps).Now(context.Background())
	var outcome Outcome
	if err != nil || json.Unmarshal(raw, &outcome) != nil || outcome.Result != "restarting" || outcome.To != newVersion {
		t.Fatalf("outcome %s, %v", raw, err)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("installed binary = %q", got)
	}
	h.waitExit()
}
