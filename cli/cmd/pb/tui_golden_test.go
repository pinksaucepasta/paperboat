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
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/shared/policy"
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
	machine := api.UserMachine{ID: "m1", Alias: "studio", CanManage: true}
	machine.Capabilities.TerminalHost.Configured = true
	machine.Capabilities.FileReceive.Configured = true
	machine.Capabilities.EnvironmentInjection.Configured = true
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no workspace or machine from the host running the test
	root := newRootCommand()
	if err := root.PersistentFlags().Set("config", filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	root.SetContext(ctx)
	view := testHomeView()
	view.inbox = 1
	form := &shareForm{options: shareOptions{target: "3000"}, defaults: policy.DefaultAccess{Previews: "public", Tunnels: "public"}, submit: selector.Item{ID: "submit", Title: "Share", Description: "Make the link and copy it", Action: true}}
	link := shareLink{kind: "preview", id: "preview_1", url: "https://quiet-river-7.preview.example.test", target: "http://127.0.0.1:3000", access: "private", state: "ready", here: true}
	change := &shareForm{change: true, suggest: "quiet-river-7", options: shareOptions{target: link.target, access: "private"}, submit: selector.Item{ID: "submit", Title: "Save", Description: "The link stays the same", Action: true}}
	permanent := *change
	permanent.options.name = "web"
	sharedFile := link
	sharedFile.target = "file://item_1"
	shares := shareData{services: []machineservices.Service{{Port: 3000}, {Port: 5432}}, names: map[uint16]string{3000: "node", 5432: "postgres"}, links: []shareLink{link, {kind: "tunnel", id: "tun_1", name: "docs", access: "public", state: "paused"}}}
	home := &homeData{command: root, view: view}
	screens := map[string]selector.Options{
		"home":          homeMenu(root, home, false, ""),
		"home-new":      {Header: brandDisplay("dev", "Not signed in"), Items: homeRows(ctx, homeView{loaded: true, err: config.ErrNoCredentials}), Select: "open", Back: "quit"},
		"share":         {Title: "Share a port", Items: shares.items(), Select: "share"},
		"share-options": {Title: "Share port 3000", Items: form.items()},
		"link":          {Title: link.url, Subtitle: "Who can open it: Only me", Items: linkItems(link)},
		"link-file":     {Title: link.url, Subtitle: "Who can open it: Only me", Items: linkItems(sharedFile)},
		"link-change":   {Title: "Change " + link.url, Items: change.items()},
		"link-named":    {Title: "Change " + link.url, Items: permanent.items()},
		"tunnel":        {Title: "https://docs.example.test", Items: linkItems(shareLink{kind: "tunnel", url: "https://docs.example.test"})},
		"settings":      {Title: "Settings", Subtitle: "Preferences are local to this computer", Items: settingsItems(root, draft)},
		"machine":       {Title: "studio", Subtitle: "online", Items: machineHomeActions(machine)},
	}
	for name, options := range screens {
		t.Run(name, func(t *testing.T) {
			options.Context = ctx
			got := selector.RenderFrame(options, 80, 30)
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
