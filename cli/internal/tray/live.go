package tray

import "strings"

// Latch keeps the connection switch where the user last put it: a click shows at once, and a menu the feed built
// before it heard of the click never moves the switch back. Its methods are not safe for concurrent use.
type Latch struct {
	click int // the last click's number, 0 before the first
	on    bool
	menu  Menu
}

// Click records a click on the switch and returns the request for the feed and the menu to show now.
func (l *Latch) Click(on bool) (Request, Menu) {
	l.click++
	l.on = on
	return Request{Action: SwitchAction(on), Click: l.click}, l.Show(l.menu)
}

// Show returns the menu to draw for one the feed sent.
func (l *Latch) Show(menu Menu) Menu {
	l.menu = menu
	if menu.Click >= l.click || len(menu.Items) == 0 || !menu.Items[0].Switch {
		return menu
	}
	status := switching(l.on)
	menu.Icon, menu.Tooltip = IconConnecting, "Paperboat: "+status
	menu.Items = append([]Item(nil), menu.Items...)
	row := &menu.Items[0]
	row.ID, row.Subtitle, row.Checked = SwitchAction(!l.on), status, l.on
	return menu
}

// Reset forgets the clicks: the feed that counted them ended.
func (l *Latch) Reset() { l.click = 0 }

// sameRow reports whether b is a in a newer menu, so its row is changed in place: rows with an action by the action,
// others by the first word of their title ("Machines (3 online)").
func sameRow(a, b Item) bool {
	if a.Separator || b.Separator || a.Switch || b.Switch {
		return a.Separator == b.Separator && a.Switch == b.Switch
	}
	word := func(title string) string {
		first, _, _ := strings.Cut(title, " ")
		return strings.TrimRight(first, ":")
	}
	return a.ID == b.ID && (len(a.Children) > 0) == (len(b.Children) > 0) && (a.ID != "" || word(a.Title) == word(b.Title))
}

// Kept is, for each row of next, the row of shown it takes over, or -1 for a new row: in order, and as many as
// possible, so an open menu keeps its highlighted row and its open submenu.
func Kept(shown, next []Item) []int {
	// best[i][j] is how many rows shown[i:] and next[j:] share.
	best := make([][]int, len(shown)+1)
	for i := range best {
		best[i] = make([]int, len(next)+1)
	}
	for i := len(shown) - 1; i >= 0; i-- {
		for j := len(next) - 1; j >= 0; j-- {
			best[i][j] = max(best[i+1][j], best[i][j+1])
			if sameRow(shown[i], next[j]) {
				best[i][j] = max(best[i][j], 1+best[i+1][j+1])
			}
		}
	}
	kept := make([]int, len(next))
	i := 0
	for j := range next {
		kept[j] = -1
		for i < len(shown) && best[i][j] > best[i][j+1] && best[i+1][j] == best[i][j] {
			i++ // the row at i is gone; next[j] is a later one
		}
		if i < len(shown) && best[i][j] > best[i][j+1] && sameRow(shown[i], next[j]) {
			kept[j] = i
			i++
		}
	}
	return kept
}
