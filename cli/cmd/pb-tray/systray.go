//go:build windows || linux

package main

import (
	"image/color"
	"slices"
	"sync"

	"fyne.io/systray"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// systrayBackend draws the menu with fyne.io/systray: the Win32 notification area menu on Windows, a
// StatusNotifierItem with a D-Bus menu on Linux (the protocol GNOME's AppIndicator extension, KDE and Xfce read).
type systrayBackend struct {
	click func(string)

	mu    sync.Mutex
	menu  tray.Menu
	shown bool
	dark  bool          // the taskbar or panel is dark: a white icon
	stop  chan struct{} // closed when the current menu's items are replaced
	rows  []*systrayRow // the current menu's rows but separators, a submenu's after its parent
	icon  tray.Icon
}

// systrayRow is a drawn row; item is what it shows and does now (systrayBackend.mu).
type systrayRow struct {
	entry *systray.MenuItem
	item  tray.Item
}

func newBackend(click func(string)) backend {
	return &systrayBackend{click: click, stop: make(chan struct{})}
}

func (b *systrayBackend) run(ready func()) {
	systray.Run(func() {
		systray.SetTitle("Paperboat")
		b.mu.Lock()
		b.dark = panelIsDark()
		b.mu.Unlock()
		b.setIcon(tray.IconConnecting)
		watchPanelTheme(func(dark bool) {
			b.mu.Lock()
			b.dark = dark
			icon := b.icon
			b.mu.Unlock()
			b.setIcon(icon)
		})
		ready()
	}, func() {})
}

func (b *systrayBackend) quit() { systray.Quit() }

// openMenu is a no-op: the screenshot runs open the Windows menu with the icon's callback message and the Linux
// panel's with a click (tools/tray-screenshots).
func openMenu(backend) {}

func (b *systrayBackend) setIcon(icon tray.Icon) {
	b.mu.Lock()
	b.icon = icon
	ink := inkFor(b.dark)
	b.mu.Unlock()
	systray.SetIcon(trayIconBytes(icon, ink))
}

// show changes the rows in place while the menu keeps its shape, so an open menu stays. With rows added or removed it
// is rebuilt: Linux hosts apply such dbusmenu layout updates inconsistently.
func (b *systrayBackend) show(menu tray.Menu) {
	b.mu.Lock()
	if b.shown && sameMenu(b.menu, menu) {
		b.mu.Unlock()
		return
	}
	iconChanged := !b.shown || b.menu.Icon != menu.Icon
	inPlace := b.shown && sameShape(b.menu.Items, menu.Items)
	b.menu, b.shown = menu, true
	if inPlace {
		rows := b.rows
		b.mu.Unlock()
		if iconChanged {
			b.setIcon(menu.Icon)
		}
		systray.SetTooltip(menu.Tooltip)
		b.change(rows, menu.Items)
		return
	}
	b.rows = nil
	close(b.stop)
	b.stop = make(chan struct{})
	stop := b.stop
	b.mu.Unlock()
	if iconChanged {
		b.setIcon(menu.Icon)
	}
	systray.SetTooltip(menu.Tooltip)
	systray.ResetMenu()
	for _, item := range menu.Items {
		b.add(nil, item, stop)
	}
}

func sameMenu(a, b tray.Menu) bool { return a.Text() == b.Text() }

// sameShape reports whether both menus have the same kinds of rows, submenus included. A row with an action keeps
// one: only those listen for clicks.
func sameShape(a, b []tray.Item) bool {
	return slices.EqualFunc(a, b, func(a, b tray.Item) bool {
		return a.Separator == b.Separator && a.Switch == b.Switch && a.Checkbox == b.Checkbox &&
			(a.ID == "") == (b.ID == "") && sameShape(a.Children, b.Children)
	})
}

// change gives the rows their new items, touching only what differs, and returns the rows left.
func (b *systrayBackend) change(rows []*systrayRow, items []tray.Item) []*systrayRow {
	for _, item := range items {
		if item.Separator {
			continue
		}
		row := rows[0]
		b.mu.Lock()
		old := row.item
		row.item = item
		b.mu.Unlock()
		if title := item.PlainTitle(); title != old.PlainTitle() {
			row.entry.SetTitle(title)
		}
		if item.Tooltip != old.Tooltip {
			row.entry.SetTooltip(item.Tooltip)
		}
		if item.Checked && !old.Checked {
			row.entry.Check()
		} else if !item.Checked && old.Checked {
			row.entry.Uncheck()
		}
		if item.Disabled && !old.Disabled {
			row.entry.Disable()
		} else if !item.Disabled && old.Disabled {
			row.entry.Enable()
		}
		rows = b.change(rows[1:], item.Children)
	}
	return rows
}

func (b *systrayBackend) add(parent *systray.MenuItem, item tray.Item, stop chan struct{}) {
	if item.Separator {
		if parent == nil {
			systray.AddSeparator()
		} else {
			parent.AddSeparator()
		}
		return
	}
	// A Windows or Linux menu has no switch: one checkable row, "Paperboat: Connected".
	title, checkbox := item.PlainTitle(), item.Checkbox || item.Switch
	var entry *systray.MenuItem
	switch {
	case parent == nil && checkbox:
		entry = systray.AddMenuItemCheckbox(title, item.Tooltip, item.Checked)
	case parent == nil:
		entry = systray.AddMenuItem(title, item.Tooltip)
	case checkbox:
		entry = parent.AddSubMenuItemCheckbox(title, item.Tooltip, item.Checked)
	default:
		entry = parent.AddSubMenuItem(title, item.Tooltip)
	}
	row := &systrayRow{entry: entry, item: item}
	b.mu.Lock()
	b.rows = append(b.rows, row)
	b.mu.Unlock()
	if item.Disabled {
		entry.Disable()
	}
	for _, child := range item.Children {
		b.add(entry, child, stop)
	}
	if item.ID == "" {
		return
	}
	go func() {
		for {
			select {
			case <-stop:
				return
			case _, ok := <-entry.ClickedCh:
				if !ok { // the row was removed
					return
				}
				b.mu.Lock()
				id := row.item.ID
				b.mu.Unlock()
				b.click(id)
			}
		}
	}()
}

// inkFor is the icon colour for the panel: white on a dark taskbar or panel, black on a light one.
func inkFor(dark bool) color.NRGBA {
	if dark {
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	}
	return color.NRGBA{A: 255}
}
