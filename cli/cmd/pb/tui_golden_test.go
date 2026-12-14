package main

import (
	"context"
	"flag"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

var updateTUIGolden = flag.Bool("update-tui", false, "rewrite testdata/tui/*.golden")

// TestTUIScreensGolden pins the item lists, order and wording of the main TUI screens as
// rendered on a dark UTF-8 terminal. Run with -update-tui after an intended change.
func TestTUIScreensGolden(t *testing.T) {
	shorttemp.LocalRoot(t) // machineHomeActions reads the machine identity (configuredMachineID) for the FileReceive machine below
	t.Setenv("LC_ALL", "en_US.UTF-8")
	t.Setenv("NO_COLOR", "")
	selector.ObserveBackground(tea.BackgroundColorMsg{Color: color.Black})
	ctx := preferences.WithContext(context.Background(), preferences.Default())
	draft := &preferenceDraft{original: preferences.Default(), doc: preferences.Default()}
	machine := api.UserMachine{ID: "m1", Alias: "studio"}
	machine.Capabilities.TerminalHost.Configured = true
	machine.Capabilities.FileReceive.Configured = true
	machine.Capabilities.EnvironmentInjection.Configured = true
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no workspace or machine from the host running the test
	root := newRootCommand()
	if err := root.PersistentFlags().Set("config", filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	root.SetContext(ctx)
	screens := map[string]selector.Options{
		"home":     {Header: brandDisplay("dev", "Not signed in"), Title: "What do you want to do?", Items: homeItems()},
		"settings": {Title: "Settings", Subtitle: "Preferences are local to this computer", Items: settingsItems(root, draft)},
		"machine":  {Title: "studio", Subtitle: "online", Items: machineHomeActions(machine)},
	}
	for name, options := range screens {
		t.Run(name, func(t *testing.T) {
			options.Context = ctx
			got := selector.RenderFrame(options, 80, 3*len(options.Items)+10)
			if dir := os.Getenv("PB_TUI_SHOT_DIR"); dir != "" {
				_ = os.WriteFile(filepath.Join(dir, name+".ans"), []byte(got), 0o644)
			}
			path := filepath.Join("testdata", "tui", name+".golden")
			if *updateTUIGolden {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden (run with -update-tui): %v", err)
			}
			if got != string(want) {
				t.Fatalf("%s changed; run -run TestTUIScreensGolden -update-tui and review\n got:\n%s\nwant:\n%s", name, got, want)
			}
		})
	}
}
