package rootupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// Installing a bundle or a supplied build never changes the automatic-update choice, which lives in
// settings.json alone. The default without the file is the opposite of the saved choice, so a deleted
// or rewritten file shows.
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
				if err := saveSettings(saved); err != nil {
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
