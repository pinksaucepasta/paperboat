//go:build linux

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// The app's files on Linux (variables for tests): beside pb in root-only /usr/lib/paperboat, an XDG autostart entry
// every desktop session reads (GNOME, KDE, Xfce, ...), and an applications entry so the app can be started again
// from the desktop's launcher after Quit.
var (
	trayLinuxBinary    = "/usr/lib/paperboat/pb-tray"
	trayLinuxIcon      = "/usr/lib/paperboat/paperboat.png"
	trayLinuxAutostart = "/etc/xdg/autostart/paperboat.menubar.desktop"
	trayLinuxLauncher  = "/usr/share/applications/paperboat.menubar.desktop"
	traySessionDirs    = []string{"/usr/share/xsessions", "/usr/share/wayland-sessions"}
)

// TrayExecutable is where EnsureTray places the menu bar app.
func TrayExecutable() string { return trayLinuxBinary }

// TrayPossible reports whether this pb carries the app and the computer has a desktop (a display manager lists its sessions). A
// server without one gets nothing.
func TrayPossible() bool { return len(trayPayload()) > 0 && linuxHasDesktop() }

// placeTray places this pb's menu bar app, its autostart entry and its launcher entry.
func placeTray(context.Context) error {
	if !TrayPossible() {
		return nil
	}
	payload := trayPayload()
	var result error
	for _, file := range []struct {
		path string
		data []byte
		mode os.FileMode
	}{
		{trayLinuxBinary, payload, 0o755},
		{trayLinuxIcon, tray.AppIconPNG(256), 0o644},
		{trayLinuxAutostart, trayDesktopEntry(trayLinuxBinary, trayLinuxIcon, true), 0o644},
		{trayLinuxLauncher, trayDesktopEntry(trayLinuxBinary, trayLinuxIcon, false), 0o644},
	} {
		if _, err := writeTrayFile(file.path, file.data, file.mode); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

// linuxHasDesktop reports whether a display manager offers an X11 or Wayland session here.
func linuxHasDesktop() bool {
	for _, dir := range traySessionDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".desktop") {
				return true
			}
		}
	}
	return false
}

// trayDesktopEntry is the freedesktop entry that starts the app: at login (autostart, --login: the app quits at once
// for an account that turned Open at Login off) or from the launcher.
func trayDesktopEntry(binary, icon string, login bool) []byte {
	exec := binary
	if login {
		exec += " --login"
	}
	lines := []string{
		"[Desktop Entry]",
		"Type=Application",
		"Name=Paperboat",
		"Comment=Paperboat status, machines and updates in the panel",
		"Exec=" + exec,
		"Icon=" + icon,
		"Terminal=false",
		"Categories=Network;",
	}
	if login {
		lines = append(lines, "NoDisplay=true", "X-GNOME-Autostart-enabled=true")
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// removeTray stops every running copy of the app and removes its files.
func removeTray(ctx context.Context) error {
	result := stopTrayProcesses(ctx, trayLinuxBinary)
	for _, path := range []string{trayLinuxAutostart, trayLinuxLauncher, trayLinuxIcon, trayLinuxBinary} {
		result = errors.Join(result, removeTrayFile(path))
	}
	_ = os.Remove(filepath.Dir(trayLinuxBinary)) // /usr/lib/paperboat, only once empty
	return result
}
