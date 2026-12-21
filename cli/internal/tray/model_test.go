package tray

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares got with testdata/name, or rewrites it with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/tray -update to create it); the menu is:\n%s", err, got)
	}
	if got != string(want) {
		t.Errorf("%s changed:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// Every demo state's menu, as text: the menu a user sees in each state is reviewed in testdata/menu-*.txt.
func TestMenuForEveryState(t *testing.T) {
	states := DemoStates()
	if len(states) != len(DemoNames) {
		t.Fatalf("DemoNames lists %d states, DemoStates has %d", len(DemoNames), len(states))
	}
	for _, name := range DemoNames {
		state, ok := states[name]
		if !ok {
			t.Fatalf("no demo state %q", name)
		}
		t.Run(name, func(t *testing.T) { golden(t, "menu-"+name+".txt", Build(state).Text()) })
	}
}

func findItem(items []Item, id string) (Item, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
		if found, ok := findItem(item.Children, id); ok {
			return found, true
		}
	}
	return Item{}, false
}

func TestMenuRules(t *testing.T) {
	states := DemoStates()
	// Hundreds of machines stay a usable native menu: at most MaxMachines, the rest in the Console.
	menu := Build(states["many-machines"])
	machines := 0
	for _, item := range menu.Items {
		if strings.HasPrefix(item.Title, "Machines") {
			for _, child := range item.Children {
				if len(child.Children) > 0 {
					machines++
				}
			}
		}
	}
	if machines != MaxMachines {
		t.Fatalf("listed %d machines, want %d", machines, MaxMachines)
	}
	if _, ok := findItem(menu.Items, ActionMachines); !ok {
		t.Fatal("no Show All in Console item")
	}
	// Online machines come first: 27 of the 40 are online, so the 15 listed are all online (build-03 is offline).
	if text := menu.Text(); !strings.Contains(text, "build-01") || strings.Contains(text, "build-03") {
		t.Fatalf("online machines are not listed first:\n%s", text)
	}
	// Another account sees status only: no Connect, Update or sign-in.
	other := Build(states["other-account"])
	for _, id := range []string{ActionDisconnect, ActionConnect, ActionUpdate, ActionSignIn, ActionAutoUpdate, ActionSignOut} {
		if _, ok := findItem(other.Items, id); ok {
			t.Errorf("another account's menu offers %s", id)
		}
	}
	// Quit is last everywhere, with its macOS key equivalent.
	for name, state := range states {
		items := Build(state).Items
		if last := items[len(items)-1]; last.ID != ActionQuit || last.Key != "q" {
			t.Errorf("%s: last item is %+v, want Quit", name, last)
		}
	}
	// Hide from Menu Bar is under Settings in every state, including when paperboatd is not running.
	for name, state := range states {
		settings, _ := findTitle(Build(state).Items, "Settings")
		if _, ok := findItem(settings.Children, ActionHide); !ok {
			t.Errorf("%s: no Hide from Menu Bar under Settings", name)
		}
	}
	// Connection is one switch row (app name, status, switch): on while connected or connecting, and a click does
	// the opposite. A menu that cannot draw a switch shows it as one checkable row "Paperboat: Connected".
	for name, want := range map[string]struct {
		id, status string
		on         bool
	}{
		"connected": {ActionDisconnect, "Connected", true}, "connecting": {ActionDisconnect, "Connecting…", true},
		"disconnected": {ActionConnect, "Disconnected", false}, "reconnecting": {ActionDisconnect, "Reconnecting…", true},
	} {
		first := Build(states[name]).Items[0]
		if !first.Switch || first.ID != want.id || first.Checked != want.on || first.Subtitle != want.status || first.PlainTitle() != "Paperboat: "+want.status {
			t.Errorf("%s: first row is %+v, want a switch %s on=%v saying %q", name, first, want.id, want.on, want.status)
		}
	}
	for _, name := range []string{"not-running", "signed-out", "other-account"} {
		if first := Build(states[name]).Items[0]; first.Switch || first.ID != "" {
			t.Errorf("%s: %+v has nothing to switch, want a plain status label", name, first)
		}
	}
	// The icon names the most urgent state.
	for name, want := range map[string]Icon{
		"connected": IconConnected, "disconnected": IconOff, "connecting": IconConnecting, "reconnecting": IconConnecting,
		"signed-out": IconAttention, "health-error": IconAttention, "update-rolled-back": IconAttention,
		"update-available": IconUpdate, "updating": IconUpdate, "inbox": IconInbox, "not-running": IconOff,
	} {
		if got := Build(states[name]).Icon; got != want {
			t.Errorf("%s: icon %s, want %s", name, got, want)
		}
	}
}

// Build is a pure function: the same state gives the same menu text.
func TestBuildIsStable(t *testing.T) {
	for _, name := range DemoNames {
		first := Build(DemoStates()[name]).Text()
		if again := Build(DemoStates()[name]).Text(); again != first {
			t.Fatalf("%s: two builds differ", name)
		}
	}
}

func findTitle(items []Item, title string) (Item, bool) {
	for _, item := range items {
		if item.Title == title {
			return item, true
		}
	}
	return Item{}, false
}
