package rootupdate

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// Restored from main (updated/preferences_anchor_test.go): anchorWindow (rootupdate.go) records the window the
// running version was last kept through, so a first window missed while asleep stays due instead of being read
// as a version chosen outside a window and marked done without an install (smoke 1127 AU3/AU3M).
func TestMissedFirstWindowStaysDueAfterSettingsChange(t *testing.T) {
	h := setup(t, oldVersion)
	path := updatePath(maintenanceName)
	settings := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: true, LocalTime: "20:58"}
	changed := time.Date(2026, 11, 27, 20, 56, 50, 0, time.Local)
	woke := time.Date(2026, 11, 27, 20, 58, 33, 0, time.Local)
	now := changed
	h.deps.Now = func() time.Time { return now }
	updater := New(h.deps)

	// Switched (or retimed) on two minutes before the window, with no maintenance record yet: unchanged is
	// false, as previous settings at a different time compute it in UpdateSettings.
	updater.anchorWindow(false, settings)
	state, err := autoupdate.LoadMaintenanceState(path)
	if err != nil {
		t.Fatal(err)
	}
	if due, err := settings.Due(path, woke, state, oldVersion); err != nil || !due {
		t.Fatalf("missed window after wake: due=%v err=%v, want due", due, err)
	}
	// A pending attempt for this version and time survives another settings change.
	if err := autoupdate.SaveMaintenanceState(path, settings, woke, true, oldVersion); err != nil {
		t.Fatal(err)
	}
	pending, _ := autoupdate.LoadMaintenanceState(path)
	now = woke.Add(time.Minute)
	updater.anchorWindow(false, settings)
	if again, _ := autoupdate.LoadMaintenanceState(path); again != pending {
		t.Fatalf("pending attempt rewritten: %+v -> %+v", pending, again)
	}
}

// The same settings again after a missed window keep that window due; switching on again from off records it,
// as a re-enable after the window.
func TestUnchangedSettingsKeepMissedWindowDue(t *testing.T) {
	h := setup(t, oldVersion)
	path := updatePath(maintenanceName)
	settings := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: true, LocalTime: "04:00"}
	if err := autoupdate.SaveMaintenanceState(path, settings, time.Date(2026, 11, 26, 5, 0, 0, 0, time.Local), false, oldVersion); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.Local) // slept across today's 04:00
	h.deps.Now = func() time.Time { return now }
	updater := New(h.deps)

	updater.anchorWindow(true, settings)
	state, _ := autoupdate.LoadMaintenanceState(path)
	if due, err := settings.Due(path, now, state, oldVersion); err != nil || !due {
		t.Fatalf("unchanged settings cancelled the missed window: due=%v err=%v", due, err)
	}
	// Previous settings were off, so unchanged is false: the re-enable records today's window as run.
	updater.anchorWindow(false, settings)
	state, _ = autoupdate.LoadMaintenanceState(path)
	if due, _ := settings.Due(path, now, state, oldVersion); due {
		t.Fatal("re-enabled after today's window: installs at once")
	}
}
