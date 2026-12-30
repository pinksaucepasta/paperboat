package tray

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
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

// Maintenance is the menu's state line, whole and narrow, without the look of an error.
func TestMaintenanceIsAState(t *testing.T) {
	menu := Build(DemoStates()["maintenance"])
	if menu.Icon != IconConnecting || menu.Items[0].Subtitle != "Paperboat is under maintenance." || menu.Items[1].Title != "We expect to be back around 14:30." {
		t.Fatalf("menu = %q", menu.Text())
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
		// The demo's exit node has a request waiting in the Inbox too: the exit node is what the icon shows.
		"exit-node": IconExit, "exit-node-offline": IconExitBlocked, "exit-node-withdrawn": IconExitBlocked,
		"exit-node-unreadable": IconExitBlocked, "exit-node-other-proxy": IconAttention,
	} {
		if got := Build(states[name]).Icon; got != want {
			t.Errorf("%s: icon %s, want %s", name, got, want)
		}
	}
}

// An exit node chosen while Paperboat does not carry traffic for this account is no exit node in use: the system proxy
// is put back then. And the menu stays usable, and Windows' tooltip whole, with many machines and long names.
func TestExitNodeMenuEdges(t *testing.T) {
	for name, change := range map[string]func(*State){
		"off": func(s *State) { s.Service = ServiceOff }, "starting": func(s *State) { s.Service = ServiceStarting },
		"signed out": func(s *State) { s.SignedIn = false }, "another account": func(s *State) { s.Controls = false },
	} {
		s := DemoStates()["exit-node-offline"]
		change(&s)
		if menu := Build(s); menu.Icon == IconExit || menu.Icon == IconExitBlocked || strings.Contains(menu.Text(), "blocked") {
			t.Errorf("%s: %s", name, menu.Text())
		}
	}
	s := DemoStates()["exit-node"]
	account := *s.Snapshot.Account
	account.ExitNodes = nil
	for i := range 40 {
		account.ExitNodes = append(account.ExitNodes, localapi.ExitNode{ID: fmt.Sprintf("m_%02d", i), Name: fmt.Sprintf("%02d-", i) + strings.Repeat("x", 200), Online: true, Workspaces: []string{"personal"}})
	}
	s.Snapshot.Account = &account
	s.Exit.Selection.MachineID = "m_39"
	menu := Build(s)
	if item := exitNodeItem(s); len(item.Children) != 2+MaxMachines+2 || !item.Children[2+MaxMachines].Checked {
		t.Errorf("%d rows, want None, %d machines, the chosen one and the rest counted:\n%s", len(item.Children), MaxMachines, menu.Text())
	}
	account.ExitNodes[39].Online = false
	if tooltip := Build(s).Tooltip; len([]rune(tooltip)) > 127 {
		t.Errorf("tooltip of %d characters", len([]rune(tooltip)))
	}
	account.ExitNodes = []localapi.ExitNode{{ID: "m_39", Name: "away", Online: true, Workspaces: []string{"acme"}}}
	if text := Build(s).Text(); !strings.Contains(text, "no longer available") {
		t.Errorf("Personal's exit node is used through another workspace's offer:\n%s", text)
	}
	s.Snapshot.Account, s.Exit = &localapi.AccountStatus{}, Exit{}
	if text := Build(s).Text(); !strings.Contains(text, "No machine you may use is offered as an exit node") {
		t.Errorf("no exit node to choose is not said:\n%s", text)
	}
	s.Snapshot.Account = &localapi.AccountStatus{ExitNodes: []localapi.ExitNode{{ID: "m_1", Name: "away", Online: true, Workspaces: []string{"acme"}}}}
	s.Workspace = []Workspace{{ID: "personal", Name: "Personal"}, {ID: "acme", Name: "Acme"}}
	if nodes := exitNodes(s); len(nodes) != 0 {
		t.Errorf("with no active workspace, exit nodes listed: %+v", nodes)
	}
	if text := Build(s).Text(); strings.Contains(text, "away") {
		t.Errorf("with no active workspace, menu lists another workspace's exit node:\n%s", text)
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

// A raw error as a health title made the macOS menu as wide as the screen.
func TestLongHealthLineStaysNarrow(t *testing.T) {
	state := DemoStates()["health-error"]
	state.Snapshot.Health = []localapi.HealthItem{{Code: "x", Severity: "error", Title: strings.Repeat("long ", 40)}}
	for _, item := range Build(state).Items {
		if len([]rune(item.Title)) > maxHealthLine {
			t.Fatalf("menu row is %d characters wide: %q", len([]rune(item.Title)), item.Title)
		}
	}
}

// Each way a computer can stand to its server's version has its own row, and only an installable one is clickable.
func TestUpdateRows(t *testing.T) {
	for state, want := range map[string]string{
		"waiting":   "Update waiting: 2026.12.18.0  <update>",
		"available": "Update available: 2026.12.18.0  <update>",
		"needed":    "Update needed: 2026.12.18.0  <update>",
		"held":      "Waiting for an open SSH session  (disabled)\nUpdate now: 2026.12.18.0  <update>",
		"updating":  "Updating to 2026.12.18.0…  (disabled)",
		"newer":     "Newer than your server: ask your admin  (disabled)",
		"withdrawn": "2026.12.16.0 was withdrawn: tell your admin  (disabled)",
		"unknown":   "Server names an unknown version: tell your admin  (disabled)",
	} {
		s := DemoStates()["update-available"]
		s.Update.State, s.Update.Held, s.Update.ServerVersion = state, "ssh stream", "2026.12.16.0"
		if text := Build(s).Text(); !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("%s: no %q in:\n%s", state, want, text)
		}
	}
	s := DemoStates()["update-available"]
	s.Update.State = ""
	if text := Build(s).Text(); strings.Contains(text, "2026.12.18.0") {
		t.Errorf("nothing to say, but:\n%s", text)
	}
}
