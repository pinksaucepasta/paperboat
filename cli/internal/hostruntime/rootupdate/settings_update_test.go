package rootupdate

import (
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// saveSettings replaces the whole settings file through UpdateSettings, the one writer.
func saveSettings(settings autoupdate.Preferences) error {
	return UpdateSettings(false, func(p *autoupdate.Preferences) error { *p = settings; return nil })
}

// Two concurrent pb update settings calls (--auto=false, --time=03:00) both land: the second loads after the first
// saved. Mutation: loading outside settingsLock (the old LoadSettings-then-save handler) loses the first change.
func TestConcurrentSettingsUpdatesBothSurvive(t *testing.T) {
	setup(t, oldVersion)
	if err := saveSettings(autoupdate.DefaultPreferences(true)); err != nil {
		t.Fatal(err)
	}
	inside, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- UpdateSettings(false, func(p *autoupdate.Preferences) error {
			close(inside)
			time.Sleep(50 * time.Millisecond) // the other change arrives meanwhile
			p.Enabled = false
			return nil
		})
	}()
	<-inside
	if err := UpdateSettings(false, func(p *autoupdate.Preferences) error { p.LocalTime = "03:00"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(true)
	if err != nil || got.Enabled || got.LocalTime != "03:00" {
		t.Fatalf("settings = %+v, %v; want automatic off at 03:00", got, err)
	}
}

// anchorWindow with disabled settings records nothing: the early return at rootupdate.go:1103 keeps a
// switched-off machine from gaining a maintenance record. Mutation: dropping the !Enabled return writes one.
func TestAnchorMaintenanceWindowSkipsDisabled(t *testing.T) {
	setup(t, oldVersion)
	settings := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: false, LocalTime: "04:00"}
	New(Deps{Version: oldVersion}).anchorWindow(true, settings)
	if exists(updatePath(maintenanceName)) {
		t.Fatal("disabled settings wrote a maintenance record")
	}
	if state, err := autoupdate.LoadMaintenanceState(updatePath(maintenanceName)); err != nil || state.Schema != "" {
		t.Fatalf("disabled settings wrote %+v (%v)", state, err)
	}
}

// Retimed (or re-enabled) after the new time has passed today: anchorWindow records today's window as run for
// the running version, so the next window is tomorrow, not an install at once. Mutation: anchorWindow writing
// nothing leaves the old 04:00 record, and the retimed Due below is due today.
// Restored from main's updated/preferences_anchor_test.go onto (Updater).anchorWindow (rootupdate.go:1103),
// whose unchanged argument is false here because the retime changed LocalTime (UpdateSettings:1068).
func TestRetimeAfterTodaysWindowWaitsForTomorrow(t *testing.T) {
	h := setup(t, oldVersion)
	path := updatePath(maintenanceName)
	old := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: true, LocalTime: "04:00"}
	if err := autoupdate.SaveMaintenanceState(path, old, time.Date(2026, 11, 26, 5, 0, 0, 0, time.Local), false, oldVersion); err != nil {
		t.Fatal(err)
	}
	retimed := old
	retimed.LocalTime = "09:00"
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	h.deps.Now = func() time.Time { return now }
	New(h.deps).anchorWindow(false, retimed)
	state, err := autoupdate.LoadMaintenanceState(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.LocalTime != "09:00" || state.LocalDate != "2026-11-27" || state.Pending || state.Active != oldVersion {
		t.Fatalf("anchored state = %+v, want today's 09:00 window recorded as run for %s", state, oldVersion)
	}
	if due, err := retimed.Due(path, now.Add(time.Second), state, oldVersion); err != nil || due {
		t.Fatalf("retime to a passed time: due=%v err=%v, want not due until tomorrow", due, err)
	}
	if due, err := retimed.Due(path, time.Date(2026, 11, 28, 9, 0, 30, 0, time.Local), state, oldVersion); err != nil || !due {
		t.Fatalf("tomorrow's window: due=%v err=%v, want due", due, err)
	}
}

// A settings change that cannot get settingsLock within settingsWait (an install's swap holds it) returns the typed
// ErrSettingsBusy without running the change. Mutation: no timer in lockSettings blocks past the guard.
func TestSettingsUpdateBusyIsTyped(t *testing.T) {
	setup(t, oldVersion)
	original := settingsWait
	t.Cleanup(func() { settingsWait = original })
	settingsWait = 20 * time.Millisecond
	settingsLock <- struct{}{}
	defer unlockSettings()
	called, done := false, make(chan error, 1)
	go func() {
		done <- UpdateSettings(false, func(*autoupdate.Preferences) error { called = true; return nil })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrSettingsBusy) || called {
			t.Fatalf("err %v, change ran %v", err, called)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("settings change blocked past its bound")
	}
}
