package rootupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// Restored from main 15fc66e584 (hostinstall/bundle_replace_test.go): installing an official bundle, or a supplied
// build, never changes the machine's automatic-update choice. The choice lives in root/update/settings.json alone
// (LoadSettings); install (rootupdate.go install) writes no settings. The default on a machine without the file is
// the opposite of the saved choice, so a settings file that an install deleted or rewrote shows as a change.
func TestBundleKeepsTheAutomaticUpdatePreferenceOfWhatItReplaces(t *testing.T) {
	apply := map[string]func(*testing.T, *harness) error{
		"official bundle": func(t *testing.T, h *harness) error {
			(&bundleFake{version: newVersion, artifact: []byte("bundled binary"), signed: []byte("bundled binary")}).install(t)
			_, err := New(h.deps).ApplySupplied(context.Background(), bundlePath(t), false)
			return err
		},
		"supplied build": func(t *testing.T, h *harness) error {
			h.reports(devVersion)
			_, err := New(h.deps).ApplySupplied(context.Background(), suppliedFile(t, "supplied binary"), false)
			return err
		},
	}
	for name, install := range apply {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, automatic=%v", name, on), func(t *testing.T) {
				h := setup(t, oldVersion)
				h.deps.AutomaticDefault = !on
				saved := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: on, LocalTime: "03:30"}
				if err := SaveSettings(saved); err != nil {
					t.Fatal(err)
				}
				if err := install(t, h); err != nil {
					t.Fatal(err)
				}
				got, err := LoadSettings(!on)
				if err != nil || got != saved {
					t.Fatalf("settings after the install = %+v, %v; want %+v", got, err, saved)
				}
				raw, err := New(h.deps).State()
				var state Status
				if err != nil || json.Unmarshal(raw, &state) != nil || state.Automatic != on || state.LocalTime != saved.LocalTime {
					t.Fatalf("state %s, %v", raw, err)
				}
				h.waitExit()
			})
		}
	}
}
