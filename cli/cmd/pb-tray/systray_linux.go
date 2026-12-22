//go:build linux

package main

import (
	"errors"
	"image/color"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// trayIconBytes is the StatusNotifierItem pixmap: 24 px, the size panels draw it at without scaling (2 px a step).
func trayIconBytes(icon tray.Icon, ink color.NRGBA) []byte { return tray.PanelPNG(icon, 24, ink) }

// panelIsDark reports whether the panel the icon sits on is dark. StatusNotifierItem carries no hint and hosts do
// not recolour pixmaps (NetBird client/ui/tray_theme_linux.go), so it is read from the desktop: GNOME Shell's top bar
// is dark in every style; elsewhere the desktop portal's colour scheme, then Xfce's GTK theme name.
func panelIsDark() bool {
	desktop := strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP"))
	if strings.Contains(desktop, "GNOME") || strings.Contains(desktop, "UNITY") {
		return true
	}
	switch portalColorScheme() {
	case 1:
		return true
	case 2:
		return false
	}
	if strings.Contains(desktop, "XFCE") { // a dark GTK theme, or the panel's own dark mode (Panel Preferences)
		theme, err := exec.Command("xfconf-query", "-c", "xsettings", "-p", "/Net/ThemeName").Output()
		if err == nil && strings.Contains(strings.ToLower(string(theme)), "dark") {
			return true
		}
		mode, err := exec.Command("xfconf-query", "-c", "xfce4-panel", "-p", "/panels/dark-mode").Output()
		return err == nil && strings.TrimSpace(string(mode)) == "true"
	}
	return !strings.Contains(desktop, "KDE") // Plasma's default Breeze panel is light
}

// portalColorScheme is org.freedesktop.appearance color-scheme: 0 no preference, 1 dark, 2 light (-1 unknown).
func portalColorScheme() int {
	conn, err := dbus.SessionBus()
	if err != nil {
		return -1
	}
	var value dbus.Variant
	call := conn.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop").
		Call("org.freedesktop.portal.Settings.Read", 0, "org.freedesktop.appearance", "color-scheme")
	if call.Err != nil || call.Store(&value) != nil {
		return -1
	}
	for {
		inner, ok := value.Value().(dbus.Variant)
		if !ok {
			break
		}
		value = inner
	}
	if scheme, ok := value.Value().(uint32); ok {
		return int(scheme)
	}
	return -1
}

// watchPanelTheme calls changed when the panel turns dark or light: on the portal's SettingChanged signal, and
// every minute for desktops without the portal (Xfce's xsettings).
func watchPanelTheme(changed func(bool)) {
	go func() {
		last := panelIsDark()
		signals := make(chan *dbus.Signal, 8)
		if conn, err := dbus.SessionBus(); err == nil {
			_ = conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.portal.Settings"), dbus.WithMatchMember("SettingChanged"))
			conn.Signal(signals)
		}
		for {
			select {
			case <-signals:
			case <-time.After(time.Minute):
			}
			if dark := panelIsDark(); dark != last {
				last = dark
				changed(dark)
			}
		}
	}()
}

// notifier posts through org.freedesktop.Notifications and runs a notification's action when it is clicked.
type notifier struct {
	once    sync.Once
	conn    *dbus.Conn
	icon    string
	mu      sync.Mutex
	actions map[uint32]string
}

var desktopNotifier notifier

// notify posts n; without a notification server (a bare window manager) it is dropped: the menu shows the state.
func (b *systrayBackend) notify(n tray.Notification) {
	if err := desktopNotifier.post(n, b.click); err != nil {
		log.Printf("Paperboat menu: notification not shown: %v", err)
	}
}

func (d *notifier) setup(click func(string)) {
	conn, err := dbus.SessionBus()
	if err != nil {
		return
	}
	d.conn, d.actions = conn, map[uint32]string{}
	//paperboat:allow-source-policy raw-user-path owner=menubar reason=per-account-notification-icon-cache
	if dir, err := os.UserCacheDir(); err == nil {
		path := filepath.Join(dir, "Paperboat", "paperboat.png")
		if os.MkdirAll(filepath.Dir(path), 0o700) == nil && os.WriteFile(path, tray.AppIconPNG(128), 0o600) == nil {
			d.icon = path
		}
	}
	_ = conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.Notifications"), dbus.WithMatchMember("ActionInvoked"))
	_ = conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.Notifications"), dbus.WithMatchMember("NotificationClosed"))
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	go func() {
		for signal := range signals {
			if len(signal.Body) != 2 {
				continue
			}
			id, _ := signal.Body[0].(uint32)
			d.mu.Lock()
			action := d.actions[id]
			delete(d.actions, id) // clicked or closed: the entry is done either way
			d.mu.Unlock()
			if signal.Name == "org.freedesktop.Notifications.ActionInvoked" && action != "" {
				click(action)
			}
		}
	}()
}

func (d *notifier) post(n tray.Notification, click func(string)) error {
	d.once.Do(func() { d.setup(click) })
	if d.conn == nil {
		return errors.New("no session bus")
	}
	var actions []string
	if n.Action != "" {
		actions = []string{"default", "Open"}
	}
	var id uint32
	err := d.conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications").
		Call("org.freedesktop.Notifications.Notify", 0, "Paperboat", uint32(0), d.icon, n.Title, n.Body, actions,
			map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("paperboat.menubar")}, int32(-1)).Store(&id)
	if err == nil && n.Action != "" {
		d.mu.Lock()
		d.actions[id] = n.Action
		d.mu.Unlock()
	}
	return err
}

// copy puts text on the clipboard with the desktop's clipboard tool (Wayland, then X11).
func (b *systrayBackend) copy(text string) error {
	candidates := [][]string{{"xclip", "-selection", "clipboard"}, {"xsel", "--clipboard", "--input"}}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		candidates = append([][]string{{"wl-copy"}}, candidates...)
	}
	for _, candidate := range candidates {
		path, err := exec.LookPath(candidate[0])
		if err != nil {
			continue
		}
		command := exec.Command(path, candidate[1:]...)
		command.Stdin = strings.NewReader(text)
		if err := command.Run(); err == nil {
			return nil
		}
	}
	return errors.New("no clipboard tool (wl-copy, xclip or xsel) is installed")
}
