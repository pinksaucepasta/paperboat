package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

// settingsScript answers the Settings screens: picks are row IDs, "" is Esc.
type settingsScript struct {
	t       *testing.T
	command *cobra.Command
	menus   []string // Settings and the leave screen
	picks   []string // every screen below them
	seen    []selector.Options
	shown   []string
}

func newSettingsScript(t *testing.T) (*settingsScript, *preferenceDraft) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s := &settingsScript{t: t, command: newRootCommand()}
	if err := s.command.PersistentFlags().Set("config", filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	next := func(queue *[]string, title string) (selector.Item, error) {
		if len(*queue) == 0 {
			t.Fatalf("unexpected screen %q", title)
		}
		id := (*queue)[0]
		*queue = (*queue)[1:]
		if id == "" {
			return selector.Item{}, selector.ErrCanceled
		}
		return selector.Item{ID: id, Title: id}, nil
	}
	s.command.SetContext(withDependencies(context.Background(), defaultHomeDependencies, func(d *homeDependencies) {
		d.menu = func(options selector.Options) (selector.Result, error) {
			queue := &s.picks
			if options.Title == "Settings" || options.Title == "Save your changes?" {
				queue, s.seen = &s.menus, append(s.seen, options)
			}
			item, err := next(queue, options.Title)
			return selector.Result{Item: item}, err
		}
		d.choose = func(_ *cobra.Command, title string, _ []selector.Item) (selector.Item, error) {
			return next(&s.picks, title)
		}
		d.showText = func(_ *cobra.Command, _, content string) error {
			s.shown = append(s.shown, content)
			return nil
		}
	}))
	draft, err := openPreferenceDraft(s.command)
	if err != nil {
		t.Fatal(err)
	}
	return s, draft
}

func (s *settingsScript) run(draft *preferenceDraft) {
	s.t.Helper()
	if err := runSettings(s.command, draft); err != nil {
		s.t.Fatal(err)
	}
	if len(s.menus) != 0 || len(s.picks) != 0 {
		s.t.Fatalf("screens not reached: menus %q picks %q", s.menus, s.picks)
	}
}

func TestSettingsEditorsOpenedAndLeftChangeNothing(t *testing.T) {
	s, draft := newSettingsScript(t)
	draft.doc.Shortcuts = map[string]preferences.Shortcut{"deploy": {Command: []string{"connect"}, Args: []string{"mac"}}}
	draft.original = preferences.Clone(draft.doc)
	s.menus = []string{"appearance", "shortcuts", "home", "status-bar", ""}
	s.picks = []string{
		"mouse", "off", "mouse", "on", "done", // changed and changed back
		"favorites", "done", "keys", "done", "defaults", "", "",
		"home", "done", "home", "", "fields",
		"machines", "done", "sessions", "done", "panels", "done", "done", "",
		"theme", "", "title", "title", "",
	}
	s.run(draft)
	if changes := draft.changes(); len(changes) != 0 {
		t.Fatalf("changes = %q", changes)
	}
}

func TestSettingsChangeList(t *testing.T) {
	before := preferences.Default()
	before.Shortcuts = map[string]preferences.Shortcut{"old": {Command: []string{"connect"}}, "keep": {Command: []string{"ssh"}}}
	before.TUI.Favorites = []string{"old"}
	after := preferences.Clone(before)
	after.TUI.Theme, after.TUI.Accent, after.TUI.Density, after.TUI.Mouse = "dark", "4", "compact", "off"
	after.TUI.Keys["tunnel_open"] = "x"
	after.Shortcuts = map[string]preferences.Shortcut{"deploy": {Command: []string{"connect"}}, "keep": {Command: []string{"ssh"}, Args: []string{"mac"}}}
	after.TUI.Favorites = []string{"deploy"}
	after.Defaults = map[string]map[string]string{"connect": {"status-bar": "off"}}
	after.TUI.HomeHidden = []string{"inbox"}
	after.TUI.Columns["machines"] = []string{"platform", "status", "id"}
	after.TUI.TunnelPanels = []string{"target", "access", "expiry"}
	builtIn := newRootCommand()
	connect, _, err := builtIn.Find([]string{"connect"})
	if err != nil {
		t.Fatal(err)
	}
	was := firstNonEmpty(connect.Flags().Lookup("status-bar").DefValue, "none")
	want := []string{
		"Theme: dark (was terminal)", "Accent color: 4 (was theme default)", "List density: compact (was comfortable)", "Mouse: off (was on)",
		"Key for tunnel open: x (was o)",
		"Shortcut added: deploy", "Shortcut changed: keep", "Shortcut removed: old",
		"Shortcut pinned: deploy", "Shortcut unpinned: old",
		"Default --status-bar for pb connect: off (was " + was + ")",
		"Home item hidden: Team Inbox",
		"Machine detail shown: id", "Machine details reordered",
		"Tunnel panel hidden: domains",
	}
	if got := preferenceChanges(before, after); !slices.Equal(got, want) {
		t.Fatalf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	bar := config.DefaultStatusBarConfig()
	changed := bar
	changed.Mode, changed.Fullscreen, changed.Theme, changed.TerminalTitle, changed.NoticeSeconds = "off", "show", "dark", true, bar.NoticeSeconds+1
	changed.Left, changed.Center, changed.Right = []string{}, []string{"terminal"}, []string{}
	changed.Colors = config.StatusBarColors{Foreground: "red", Background: "red", Accent: "red", Warning: "red", Error: "red"}
	lines := statusBarChanges(bar, changed)
	if len(lines) != 13 || lines[0] != "Status bar mode: off (was auto)" || lines[3] != "Terminal title: on (was off)" {
		t.Fatalf("status bar changes = %q", lines)
	}
	if same := statusBarChanges(bar, bar); len(same) != 0 {
		t.Fatalf("no change listed as %q", same)
	}
}

func TestSettingsLeaveAsksWithTheChanges(t *testing.T) {
	s, draft := newSettingsScript(t)
	s.menus = []string{"appearance", "", "keep", "", "", "", "save"}
	s.picks = []string{"theme", "dark", "done"}
	s.run(draft)
	leave := s.seen[2]
	if leave.Title != "Save your changes?" || !slices.Equal(leave.Lines, []string{"Theme: dark (was terminal)"}) || len(leave.Items) != 3 || leave.Back != "keep editing" {
		t.Fatalf("leave screen = %+v", leave)
	}
	if s.seen[3].Items[0].ID != "save" || s.seen[3].Items[1].ID != "discard" || !slices.Equal(s.seen[3].Lines, leave.Lines) {
		t.Fatalf("settings with changes = %+v", s.seen[3])
	}
	saved, err := preferences.Load(draft.path)
	if err != nil || saved.TUI.Theme != "dark" {
		t.Fatalf("saved theme %q err=%v", saved.TUI.Theme, err)
	}
}

func TestSettingsDiscard(t *testing.T) {
	for name, menus := range map[string][]string{
		"row":   {"appearance", "discard", ""},
		"leave": {"appearance", "", "discard"},
	} {
		t.Run(name, func(t *testing.T) {
			s, draft := newSettingsScript(t)
			s.menus, s.picks = menus, []string{"theme", "dark", "done"}
			s.run(draft)
			if len(draft.changes()) != 0 || draft.doc.TUI.Theme != "terminal" {
				t.Fatalf("not discarded: %q", draft.changes())
			}
			if revision, err := preferences.Revision(draft.path); err != nil || revision != "missing" {
				t.Fatalf("discard wrote preferences: %s %v", revision, err)
			}
		})
	}
}

func TestSettingsStatusBarIsPartOfTheDraft(t *testing.T) {
	s, draft := newSettingsScript(t)
	s.menus = []string{"status-bar", "save", ""}
	s.picks = []string{"mode", "off", "title", ""}
	load := func() *config.Config {
		cfg, err := config.Load(draft.configPath)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	menu := homeDependenciesOf(s.command.Context()).menu
	s.command.SetContext(withDependencies(s.command.Context(), defaultHomeDependencies, func(d *homeDependencies) {
		d.menu = func(options selector.Options) (selector.Result, error) {
			if len(s.seen) == 1 { // back from the Status bar screen, before Save
				cfg := load()
				if cfg.StatusBar.Mode != "auto" || cfg.StatusBar.TerminalTitle {
					t.Errorf("saved before Save: %+v", cfg.StatusBar)
				}
				cfg.Route = "next" // another setting changes while Settings is open
				if err := cfg.Save(); err != nil {
					t.Error(err)
				}
			}
			return menu(options)
		}
	}))
	s.run(draft)
	if cfg := load(); cfg.StatusBar.Mode != "off" || !cfg.StatusBar.TerminalTitle || cfg.Route != "next" {
		t.Fatalf("saved config: %+v route %q", cfg.StatusBar, cfg.Route)
	}
	if revision, err := preferences.Revision(draft.path); err != nil || revision != "missing" {
		t.Fatalf("a status bar change wrote preferences: %s %v", revision, err)
	}
}

func TestSettingsFailedSaveKeepsTheDraft(t *testing.T) {
	s, draft := newSettingsScript(t)
	other := preferences.Default()
	other.TUI.Mouse = "off"
	if err := preferences.SaveIfUnchanged(draft.path, other, draft.revision); err != nil {
		t.Fatal(err)
	}
	s.menus = []string{"appearance", "", "save", "", "discard"}
	s.picks = []string{"theme", "dark", "done"}
	menu := homeDependenciesOf(s.command.Context()).menu
	s.command.SetContext(withDependencies(s.command.Context(), defaultHomeDependencies, func(d *homeDependencies) {
		d.menu = func(options selector.Options) (selector.Result, error) {
			if len(s.seen) == 3 && len(draft.changes()) != 1 {
				t.Errorf("draft after a failed save = %q", draft.changes())
			}
			return menu(options)
		}
	}))
	s.run(draft)
	if len(s.shown) != 1 || s.shown[0] == "" {
		t.Fatalf("failure not shown: %q", s.shown)
	}
	if saved, err := preferences.Load(draft.path); err != nil || saved.TUI.Theme != "terminal" || saved.TUI.Mouse != "off" {
		t.Fatalf("other writer's file changed: %+v %v", saved.TUI, err)
	}
}

func TestEveryHomeItemCanBeHidden(t *testing.T) {
	for _, item := range homeItems() {
		doc := preferences.Default()
		doc.TUI.HomeHidden = []string{item.ID}
		shown := slices.ContainsFunc(personalizedHomeItems(doc), func(row selector.Item) bool { return row.ID == item.ID })
		if shown != (item.ID == "settings") {
			t.Fatalf("hiding %s: shown = %t", item.ID, shown)
		}
	}
}

func TestAnUnknownPreferenceValueDoesNotStopPB(t *testing.T) {
	var warnings []string
	previous := config.Warn
	config.Warn = func(message string) { warnings = append(warnings, message) }
	t.Cleanup(func() { config.Warn = previous })
	configPath := filepath.Join(t.TempDir(), "config.json")
	path, err := preferences.Path(configPath)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"version":1,"shortcuts":{"mac":{"command":["ssh"],"args":["mac"]},"gone":{"command":["no-such-command"]}},"tui":{"theme":"dark","columns":{"tunnels":["state"]}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, ctx, err := preparePreferences(newRootCommand(), []string{"--config", configPath, "config", "path"}, context.Background())
		if err != nil {
			t.Fatal(err)
		}
		doc := preferences.FromContext(ctx)
		if doc.TUI.Theme != "dark" || len(doc.Shortcuts) != 1 || doc.Shortcuts["mac"].Command == nil {
			t.Fatalf("usable preferences = %+v", doc)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], path) || !strings.Contains(warnings[0], `"tunnels"`) || !strings.Contains(warnings[0], "pb config customize reset") {
		t.Fatalf("warnings = %q", warnings)
	}
}
