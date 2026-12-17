//go:build darwin

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// The app on macOS (variables for tests): Paperboat.app in /Applications, so Spotlight and Launchpad start it again
// after Quit, and a LaunchAgent that starts it at every login in the Aqua session. The bundle is sealed with an
// ad-hoc signature on this Mac (codesign ships with macOS) after each placement, as the pb binary itself is.
var (
	trayDarwinApp     = "/Applications/Paperboat.app"
	trayDarwinAgent   = "/Library/LaunchAgents/" + trayDarwinLabel + ".plist"
	trayDarwinConsole = consoleUID
	trayRun           = runCommand
)

const (
	trayDarwinLabel    = "com.pinksaucepasta.paperboat-menu"
	trayDarwinBundleID = "com.pinksaucepasta.paperboat-menu"
)

func trayDarwinExecutable() string {
	return filepath.Join(trayDarwinApp, "Contents", "MacOS", "Paperboat")
}

// TrayExecutable is where EnsureTray places the menu bar app (inside Paperboat.app).
func TrayExecutable() string { return trayDarwinExecutable() }

// EnsureTray places this pb's menu bar app and its login item, then starts it for the account at the screen when
// the login item is new (a first install): later logins start it through launchd.
func EnsureTray(ctx context.Context, _ statedir.Install) error {
	payload := trayPayload()
	if len(payload) == 0 {
		return nil
	}
	contents := filepath.Join(trayDarwinApp, "Contents")
	changedBinary, err := writeTrayFile(trayDarwinExecutable(), payload, 0o755)
	if err != nil {
		return err
	}
	changedPlist, err := writeTrayFile(filepath.Join(contents, "Info.plist"), trayInfoPlist(buildinfo.Version), 0o644)
	if err != nil {
		return err
	}
	icon := filepath.Join(contents, "Resources", "Paperboat.icns")
	changedIcon := false
	if changedBinary || !exists(icon) {
		if changedIcon, err = writeTrayFile(icon, tray.AppIconICNS(), 0o644); err != nil {
			return err
		}
	}
	var result error
	if changedBinary || changedPlist || changedIcon {
		// Seal the bundle (Info.plist and the icon) with this Mac's ad-hoc signature; notifications need a valid one.
		signCtx, cancel := context.WithTimeout(ctx, time.Minute)
		result = trayRun(signCtx, "/usr/bin/codesign", "--force", "--sign", "-", trayDarwinApp)
		cancel()
	}
	agentExisted := exists(trayDarwinAgent)
	if _, err := writeTrayFile(trayDarwinAgent, trayLaunchAgent(trayDarwinExecutable()), 0o644); err != nil {
		return errors.Join(result, err)
	}
	if uid := trayDarwinConsole(); !agentExisted && uid > 0 {
		// Loaded now for the account at the screen; RunAtLoad starts the app. A login item already loaded is fine.
		_ = trayRun(ctx, "/bin/launchctl", "bootstrap", "gui/"+strconv.Itoa(uid), trayDarwinAgent)
	}
	return result
}

// consoleUID is the account at the Mac's screen (owner of /dev/console), 0 when nobody is logged in.
func consoleUID() int {
	info, err := os.Stat("/dev/console")
	if err != nil {
		return 0
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Uid)
	}
	return 0
}

// trayInfoPlist is the bundle's Info.plist: an agent app (LSUIElement: no Dock icon, no app menu).
func trayInfoPlist(version string) []byte {
	entries := [][2]string{
		{"CFBundleDevelopmentRegion", "en"},
		{"CFBundleDisplayName", "Paperboat"},
		{"CFBundleExecutable", "Paperboat"},
		{"CFBundleIconFile", "Paperboat"},
		{"CFBundleIdentifier", trayDarwinBundleID},
		{"CFBundleInfoDictionaryVersion", "6.0"},
		{"CFBundleName", "Paperboat"},
		{"CFBundlePackageType", "APPL"},
		{"CFBundleShortVersionString", version},
		{"CFBundleVersion", version},
		{"LSMinimumSystemVersion", "13.0"},
	}
	var body strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&body, "\t<key>%s</key>\n\t<string>%s</string>\n", entry[0], plistEscape(entry[1]))
	}
	body.WriteString("\t<key>LSUIElement</key>\n\t<true/>\n")
	return []byte(plistDocument(body.String()))
}

// trayLaunchAgent starts the app at each login in the graphical session and again after a crash; a Quit (exit 0)
// keeps it quit until the next login.
func trayLaunchAgent(executable string) []byte {
	return []byte(plistDocument(fmt.Sprintf(`	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>--login</string>
	</array>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
`, trayDarwinLabel, plistEscape(executable))))
}

func plistDocument(body string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
` + body + `</dict>
</plist>
`
}

func plistEscape(value string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(value)
}

// removeTray unloads the login item for the account at the screen, stops every running copy of the app and removes
// the bundle and the login item.
func removeTray(ctx context.Context) error {
	if uid := trayDarwinConsole(); uid > 0 {
		_ = trayRun(ctx, "/bin/launchctl", "bootout", "gui/"+strconv.Itoa(uid)+"/"+trayDarwinLabel)
	}
	result := stopTrayProcesses(ctx, trayDarwinExecutable())
	result = errors.Join(result, removeTrayFile(trayDarwinAgent))
	if info, err := os.Lstat(trayDarwinApp); err == nil {
		if info.IsDir() {
			result = errors.Join(result, os.RemoveAll(trayDarwinApp))
		} else {
			result = errors.Join(result, fmt.Errorf("%s is not the Paperboat app; left in place", trayDarwinApp))
		}
	}
	return result
}
