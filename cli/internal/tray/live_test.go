package tray

import (
	"slices"
	"testing"
)

func row(menu Menu) (string, bool) { return menu.Items[0].Subtitle, menu.Items[0].Checked }

// The switch and its line follow the last click at once, and only a menu that knows of that click moves them again.
func TestLatchHoldsTheLastClick(t *testing.T) {
	states := DemoStates()
	menu := func(name string, click int) Menu {
		s := states[name]
		s.Switch.Click = click
		return Build(s)
	}
	expect := func(step string, got Menu, status string, on bool) {
		t.Helper()
		if gotStatus, gotOn := row(got); gotStatus != status || gotOn != on || got.Items[0].ID != SwitchAction(!on) {
			t.Fatalf("%s: %+v, want %q on=%v", step, got.Items[0], status, on)
		}
	}
	var l Latch
	expect("connected", l.Show(menu("connected", 0)), "Connected", true)
	request, shown := l.Click(false)
	if request != (Request{Action: ActionDisconnect, Click: 1}) {
		t.Fatalf("request %+v", request)
	}
	expect("off", shown, "Disconnecting…", false)
	expect("an older state", l.Show(menu("reconnecting", 0)), "Disconnecting…", false)
	request, shown = l.Click(true)
	if request != (Request{Action: ActionConnect, Click: 2}) {
		t.Fatalf("request %+v", request)
	}
	expect("on again", shown, "Connecting…", true)
	expect("the first click's result", l.Show(menu("disconnected", 1)), "Connecting…", true)
	expect("the failure of the last click", l.Show(menu("connect-failed", 2)), "Couldn't connect", false)
	l.Click(true)
	l.Reset()
	expect("a new feed", l.Show(menu("disconnected", 0)), "Disconnected", false)
	// A menu without a switch is shown as it is.
	l.Click(true)
	if got := l.Show(menu("not-running", 0)); got.Text() != menu("not-running", 0).Text() {
		t.Fatalf("menu without a switch:\n%s", got.Text())
	}
}

// Rows that stay are changed in place; only rows that came or went are added or removed.
func TestKeptRows(t *testing.T) {
	states := DemoStates()
	for _, from := range DemoNames {
		for _, to := range DemoNames {
			shown, next := Build(states[from]).Items, Build(states[to]).Items
			last := -1
			for j, i := range Kept(shown, next) {
				if i < 0 {
					continue
				}
				if i <= last || !sameRow(shown[i], next[j]) {
					t.Fatalf("%s to %s: row %d takes over %d after %d", from, to, j, i, last)
				}
				last = i
			}
		}
	}
	count := func(from, to string) (added, removed int) {
		shown, next := Build(states[from]).Items, Build(states[to]).Items
		kept := Kept(shown, next)
		for _, i := range kept {
			if i < 0 {
				added++
			}
		}
		for i := range shown {
			if !slices.Contains(kept, i) {
				removed++
			}
		}
		return added, removed
	}
	for _, c := range []struct {
		from, to       string
		added, removed int
	}{
		{"connected", "connected", 0, 0}, {"connected", "disconnecting", 0, 0}, {"connected", "reconnecting", 0, 0},
		{"connected", "inbox", 1, 0}, {"inbox", "connected", 0, 1}, {"connected", "disconnect-failed", 1, 0},
		{"connected", "update-available", 2, 0}, {"loading-machines", "connected", 0, 0}, {"disconnecting", "disconnected", 0, 1},
	} {
		if added, removed := count(c.from, c.to); added != c.added || removed != c.removed {
			t.Errorf("%s to %s: %d rows added, %d removed, want %d and %d", c.from, c.to, added, removed, c.added, c.removed)
		}
	}
}
