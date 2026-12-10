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
