package rootupdate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
					if err := saveSettings(tc.saved); err != nil {
						t.Error(err)
					}
				}
				return probes < 3, "ssh stream", nil
			}
			updater := New(h.deps)
			current.Store(updater) // saveSettings anchors the window through the running updater
			t.Cleanup(func() { current.Store(nil) })
			result, err := updater.automaticCheck(context.Background())
			wantProbes := 3 // until idle
			if tc.installs {
				wantProbes++ // and once more right before the swap
			}
			if err != nil || result.Updated != tc.installs || result.Deferred || probes != wantProbes {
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
	if err := saveSettings(autoupdate.DefaultPreferences(false)); err != nil {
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

// fetchHook runs during the download.
type fetchHook struct {
	*fakeSource
	during func()
}

func (s fetchHook) Fetch(ctx context.Context, release Release) (io.ReadCloser, error) {
	s.during()
	return s.fakeSource.Fetch(ctx, release)
}

// An opt-out saved while the release downloads stops the install: install asks windowStillDue again once the
// candidate is staged. Mutation: automaticCheck passing a nil stillDue to apply installs, and this fails.
func TestAutomaticOptOutDuringDownloadInstallsNothing(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	h.deps.NewSource = func(string) (Source, error) {
		return fetchHook{h.source, func() {
			if err := saveSettings(autoupdate.DefaultPreferences(false)); err != nil {
				t.Error(err)
			}
		}}, nil
	}
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || result.Updated || result.Deferred || result.Version != oldVersion || h.source.fetches() != 1 {
		t.Fatalf("result %+v, %v, fetches %d", result, err, h.source.fetches())
	}
	if h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) || exists(PreviousBinary()) {
		t.Fatal("installed after an opt-out during the download")
	}
	if entries, _ := os.ReadDir(filepath.Dir(h.binary)); len(entries) != 1 {
		t.Fatalf("staged file left: %d entries", len(entries))
	}
	if last, _ := readLast(); last != nil {
		t.Fatalf("a cancelled automatic update recorded %+v", last)
	}
	if state, err := autoupdate.LoadMaintenanceState(updatePath(maintenanceName)); err != nil || state.Pending {
		t.Fatalf("window left pending: %+v, %v", state, err)
	}
}

// An opt-out saved between the recheck and the swap waits for the swap (settingsLock): the install completes and the
// save lands after it, so the next window sees automatic off; past settingsWait the save fails with ErrSettingsBusy
// and changes nothing. Mutations: no settingsLock in install or UpdateSettings => the save finishes during the swap
// (both cases fail); no timer in lockSettings => "bounded" blocks past its guard.
func TestAutomaticSettingsSaveWaitsForTheSwap(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait time.Duration
	}{{"waits", 5 * time.Second}, {"bounded", 20 * time.Millisecond}} {
		t.Run(tc.name, func(t *testing.T) {
			h := setup(t, oldVersion)
			automaticReady(t, oldVersion)
			original, originalWait := swapStaged, settingsWait
			t.Cleanup(func() { swapStaged, settingsWait = original, originalWait })
			settingsWait = tc.wait
			saved := make(chan error, 1)
			swapStaged = func(ctx context.Context, staged, binary, version string) error {
				start := time.Now()
				go func() { saved <- saveSettings(autoupdate.DefaultPreferences(false)) }()
				if tc.wait > time.Second {
					select {
					case err := <-saved:
						t.Errorf("settings saved during the swap: %v", err)
						saved <- err
					case <-time.After(100 * time.Millisecond):
					}
				} else {
					select {
					case err := <-saved:
						if !errors.Is(err, ErrSettingsBusy) || time.Since(start) > time.Second {
							t.Errorf("bounded save: %v after %v", err, time.Since(start))
						}
					case <-time.After(2 * time.Second):
						t.Error("settings save blocked past its bound")
					}
				}
				return original(ctx, staged, binary, version)
			}
			result, err := New(h.deps).automaticCheck(context.Background())
			if err != nil || !result.Updated || h.read(h.binary) != "new binary bytes" {
				t.Fatalf("result %+v, %v", result, err)
			}
			h.waitExit()
			if tc.wait > time.Second {
				if err := <-saved; err != nil {
					t.Fatalf("save after the swap: %v", err)
				}
			}
			got, err := LoadSettings(true)
			if err != nil || got.Enabled != (tc.wait < time.Second) {
				t.Fatalf("settings after the install: %+v, %v", got, err)
			}
		})
	}
}
