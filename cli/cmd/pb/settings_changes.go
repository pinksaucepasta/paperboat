package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
)

// changeList collects one line for each setting whose effective value differs.
type changeList []string

func (l *changeList) add(line string) { *l = append(*l, line) }

func (l *changeList) value(name, before, after string) {
	if before != after {
		l.add(fmt.Sprintf("%s: %s (was %s)", name, firstNonEmpty(after, "none"), firstNonEmpty(before, "none")))
	}
}

// list reports what became visible or hidden in an ordered list, and a new order of what stayed.
func (l *changeList) list(shown, hidden, reordered string, before, after []string, label func(string) string) {
	stayed := func(values, other []string) []string {
		return slices.DeleteFunc(slices.Clone(values), func(v string) bool { return !slices.Contains(other, v) })
	}
	for _, id := range after {
		if !slices.Contains(before, id) {
			l.add(shown + ": " + label(id))
		}
	}
	for _, id := range before {
		if !slices.Contains(after, id) {
			l.add(hidden + ": " + label(id))
		}
	}
	if !slices.Equal(stayed(before, after), stayed(after, before)) {
		l.add(reordered)
	}
}

func preferenceChanges(before, after preferences.Document) []string {
	a, b := preferences.Effective(before), preferences.Effective(after)
	same := func(id string) string { return id }
	var l changeList
	l.value("Theme", a.TUI.Theme, b.TUI.Theme)
	l.value("Accent color", firstNonEmpty(a.TUI.Accent, "theme default"), firstNonEmpty(b.TUI.Accent, "theme default"))
	l.value("List density", a.TUI.Density, b.TUI.Density)
	l.value("Mouse", a.TUI.Mouse, b.TUI.Mouse)
	for _, action := range sortedPreferenceNames(b.TUI.Keys) {
		l.value("Key for "+strings.ReplaceAll(action, "_", " "), a.TUI.Keys[action], b.TUI.Keys[action])
	}
	for _, name := range sortedPreferenceNames(b.Shortcuts) {
		old, existed := a.Shortcuts[name]
		switch current := b.Shortcuts[name]; {
		case !existed:
			l.add("Shortcut added: " + name)
		case !slices.Equal(old.Command, current.Command) || !slices.Equal(old.Args, current.Args):
			l.add("Shortcut changed: " + name)
		}
	}
	for _, name := range sortedPreferenceNames(a.Shortcuts) {
		if _, kept := b.Shortcuts[name]; !kept {
			l.add("Shortcut removed: " + name)
		}
	}
	l.list("Shortcut pinned", "Shortcut unpinned", "Pinned shortcuts reordered", a.TUI.Favorites, b.TUI.Favorites, same)
	defaultChanges(&l, a.Defaults, b.Defaults)
	var home []string
	titles := map[string]string{}
	for _, item := range homeItems() {
		home = append(home, item.ID)
		titles[item.ID] = item.Title
	}
	l.list("Home item shown", "Home item hidden", "Home items reordered",
		orderedPreferenceIDs(home, a.TUI.HomeOrder, a.TUI.HomeHidden), orderedPreferenceIDs(home, b.TUI.HomeOrder, b.TUI.HomeHidden),
		func(id string) string { return titles[id] })
	for _, table := range []struct{ id, name string }{{"machines", "Machine"}, {"sessions", "Session"}, {"tunnels", "Tunnel"}} {
		l.list(table.name+" detail shown", table.name+" detail hidden", table.name+" details reordered", a.TUI.Columns[table.id], b.TUI.Columns[table.id], same)
	}
	l.list("Tunnel panel shown", "Tunnel panel hidden", "Tunnel panels reordered", a.TUI.TunnelPanels, b.TUI.TunnelPanels, same)
	return l
}

// defaultChanges compares what each flag would be: a default set to the built-in value changes nothing.
func defaultChanges(l *changeList, before, after map[string]map[string]string) {
	root := newRootCommand()
	commands := map[string]map[string]bool{}
	for _, defaults := range []map[string]map[string]string{before, after} {
		for command, flags := range defaults {
			if commands[command] == nil {
				commands[command] = map[string]bool{}
			}
			for flag := range flags {
				commands[command][flag] = true
			}
		}
	}
	for _, command := range sortedPreferenceNames(commands) {
		target, _, err := root.Find(strings.Fields(command))
		for _, name := range sortedPreferenceNames(commands[command]) {
			builtIn := ""
			if err == nil {
				target.InheritedFlags()
				if flag := target.Flags().Lookup(name); flag != nil {
					builtIn = flag.DefValue
				}
			}
			value := func(defaults map[string]map[string]string) string {
				if configured, ok := defaults[command][name]; ok {
					return configured
				}
				return builtIn
			}
			l.value("Default --"+name+" for pb "+command, value(before), value(after))
		}
	}
}

func cliChanges(a, b cliSettings) []string {
	l := changeList(statusBarChanges(a.bar, b.bar))
	l.value("Paperboat server", a.server, b.server)
	l.value("File credential fallback", onOff(a.fileFallback), onOff(b.fileFallback))
	return l
}

func statusBarChanges(a, b config.StatusBarConfig) []string {
	var l changeList
	l.value("Status bar mode", a.Mode, b.Mode)
	l.value("Status bar in full-screen applications", a.Fullscreen, b.Fullscreen)
	l.value("Status bar theme", a.Theme, b.Theme)
	l.value("Terminal title", onOff(a.TerminalTitle), onOff(b.TerminalTitle))
	l.value("Status bar notice seconds", fmt.Sprint(a.NoticeSeconds), fmt.Sprint(b.NoticeSeconds))
	l.value("Status bar left", formatWidgetList(a.Left), formatWidgetList(b.Left))
	l.value("Status bar center", formatWidgetList(a.Center), formatWidgetList(b.Center))
	l.value("Status bar right", formatWidgetList(a.Right), formatWidgetList(b.Right))
	l.value("Status bar text color", inheritedColor(a.Colors.Foreground), inheritedColor(b.Colors.Foreground))
	l.value("Status bar background color", inheritedColor(a.Colors.Background), inheritedColor(b.Colors.Background))
	l.value("Status bar accent color", inheritedColor(a.Colors.Accent), inheritedColor(b.Colors.Accent))
	l.value("Status bar warning color", inheritedColor(a.Colors.Warning), inheritedColor(b.Colors.Warning))
	l.value("Status bar error color", inheritedColor(a.Colors.Error), inheritedColor(b.Colors.Error))
	return l
}
