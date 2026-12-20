//go:build windows || linux

package main

import (
	"image/color"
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
	icon  tray.Icon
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

// show replaces the menu. Native menus have no diffing API that works on every Linux host (dbusmenu layout updates
// are applied inconsistently), so the items are rebuilt; the feed sends a menu only when it changed.
func (b *systrayBackend) show(menu tray.Menu) {
	b.mu.Lock()
	if b.shown && sameMenu(b.menu, menu) {
		b.mu.Unlock()
		return
	}
	iconChanged := !b.shown || b.menu.Icon != menu.Icon
	b.menu, b.shown = menu, true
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

func (b *systrayBackend) add(parent *systray.MenuItem, item tray.Item, stop chan struct{}) {
	if item.Separator {
		if parent == nil {
			systray.AddSeparator()
		} else {
			parent.AddSeparator()
		}
		return
	}
	if item.Switch { // a Windows or Linux menu has no switch: one checkable row, "Paperboat: Connected"
		item.Checkbox, item.Title = true, item.PlainTitle()
	}
	var entry *systray.MenuItem
	switch {
	case parent == nil && item.Checkbox:
		entry = systray.AddMenuItemCheckbox(item.Title, item.Tooltip, item.Checked)
	case parent == nil:
		entry = systray.AddMenuItem(item.Title, item.Tooltip)
	case item.Checkbox:
		entry = parent.AddSubMenuItemCheckbox(item.Title, item.Tooltip, item.Checked)
	default:
		entry = parent.AddSubMenuItem(item.Title, item.Tooltip)
	}
	if item.Disabled {
		entry.Disable()
	}
	for _, child := range item.Children {
		b.add(entry, child, stop)
	}
	if item.ID == "" {
		return
	}
	go func(id string) {
		for {
			select {
			case <-stop:
				return
			case <-entry.ClickedCh:
				b.click(id)
			}
		}
	}(item.ID)
}

// inkFor is the icon colour for the panel: white on a dark taskbar or panel, black on a light one.
func inkFor(dark bool) color.NRGBA {
	if dark {
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	}
	return color.NRGBA{A: 255}
}
