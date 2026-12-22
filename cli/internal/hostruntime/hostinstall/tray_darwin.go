//go:build darwin

package hostinstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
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

// trayDarwinLabel is the login item's launchd label and the app's bundle identifier.
const trayDarwinLabel = "paperboat.menubar"

func trayDarwinExecutable() string {
	return filepath.Join(trayDarwinApp, "Contents", "MacOS", "Paperboat")
}

// TrayExecutable is where EnsureTray places the menu bar app (inside Paperboat.app).
func TrayExecutable() string { return trayDarwinExecutable() }

// TrayPossible reports whether this pb carries the app (every Mac has a desktop; with nobody logged in it starts at the next login).
func TrayPossible() bool { return len(trayPayload()) > 0 }

// placeTray places this pb's menu bar app and its login item, then starts it for the account at the screen when
// the login item is new (a first install): later logins start it through launchd.
func placeTray(ctx context.Context) error {
	if !TrayPossible() {
		return nil
	}
	payload := trayPayload()
	plist := trayInfoPlist(buildinfo.Version)
	var result error
	if !trayBundleCurrent(payload, plist) {
		// A failed seal still places the app (it runs; macOS refuses it notifications): the error is reported.
		result = placeTrayBundle(ctx, payload, plist)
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

// trayStampName is the file in the bundle's Resources naming the payload it holds: codesign rewrites the executable,
// so the placed binary never equals the payload byte for byte.
const trayStampName = "pb-payload.sha256"

func trayStamp(payload []byte) []byte {
	sum := sha256.Sum256(payload)
	return []byte(hex.EncodeToString(sum[:]) + "\n")
}

// trayBundleCurrent reports whether the placed bundle is this payload and Info.plist, readable by every account.
func trayBundleCurrent(payload, plist []byte) bool {
	contents := filepath.Join(trayDarwinApp, "Contents")
	stamp, err := os.ReadFile(filepath.Join(contents, "Resources", trayStampName))
	if err != nil || !bytes.Equal(stamp, trayStamp(payload)) {
		return false
	}
	if current, err := os.ReadFile(filepath.Join(contents, "Info.plist")); err != nil || !bytes.Equal(current, plist) {
		return false
	}
	if !exists(filepath.Join(contents, "Resources", "Paperboat.icns")) || !exists(filepath.Join(contents, "MacOS", "Paperboat")) {
		return false
	}
	for _, dir := range []string{trayDarwinApp, contents, filepath.Join(contents, "MacOS"), filepath.Join(contents, "Resources")} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o755 {
			return false
		}
	}
	return true
}

// openTrayTree makes every folder under root 0755 and every file 0644 (the executable 0755). Modes are not part of
// the code signature.
func openTrayTree(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return nil
		case entry.IsDir() || filepath.Base(filepath.Dir(path)) == "MacOS":
			mode = 0o755
		}
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("opening %s to every account: %w", path, err)
		}
		return nil
	})
}

// placeTrayBundle builds the bundle in root's own folder (every admin can write to /Applications, and could swap a
// folder there for a link while root writes into it), seals it with this Mac's ad-hoc signature (notifications need a
// valid one) and swaps it in with two renames, both on the Mac's data volume: a running app or a relaunch only ever sees a
// whole, signed bundle. Modes are set explicitly: paperboatd's umask (077) would leave the folders to root alone.
func placeTrayBundle(ctx context.Context, payload, plist []byte) error {
	stage := filepath.Join(statedir.RootDir(), "menu-bar")
	if err := os.RemoveAll(stage); err != nil {
		return fmt.Errorf("clearing %s: %w", stage, err)
	}
	defer os.RemoveAll(stage)
	bundle := filepath.Join(stage, filepath.Base(trayDarwinApp))
	contents := filepath.Join(bundle, "Contents")
	for _, dir := range []string{stage, bundle, contents, filepath.Join(contents, "MacOS"), filepath.Join(contents, "Resources")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			return fmt.Errorf("opening %s to every account: %w", dir, err)
		}
	}
	for _, file := range []struct {
		path string
		data []byte
		mode os.FileMode
	}{
		{filepath.Join(contents, "MacOS", "Paperboat"), payload, 0o755},
		{filepath.Join(contents, "Info.plist"), plist, 0o644},
		{filepath.Join(contents, "Resources", "Paperboat.icns"), tray.AppIconICNS(), 0o644},
		{filepath.Join(contents, "Resources", trayStampName), trayStamp(payload), 0o644},
	} {
		if err := os.WriteFile(file.path, file.data, file.mode); err != nil {
			return fmt.Errorf("writing %s: %w", file.path, err)
		}
		if err := os.Chmod(file.path, file.mode); err != nil {
			return fmt.Errorf("setting the mode of %s: %w", file.path, err)
		}
	}
	signCtx, cancel := context.WithTimeout(ctx, time.Minute)
	var sealErr error
	if err := trayRun(signCtx, "/usr/bin/codesign", "--force", "--sign", "-", bundle); err != nil {
		sealErr = fmt.Errorf("signing the menu bar app: %w", err)
	}
	cancel()
	// codesign writes Contents/_CodeSignature under the same umask: open it to every account too, or the seal
	// reads as broken for the person at the screen (codesign -v: invalid resource directory; found on a real Mac).
	if err := openTrayTree(bundle); err != nil {
		return errors.Join(sealErr, err)
	}
	old := filepath.Join(stage, "previous.app")
	hadOld := false
	if info, err := os.Lstat(trayDarwinApp); err == nil {
		if !info.IsDir() {
			return errors.Join(sealErr, fmt.Errorf("%s is not the Paperboat app; left in place", trayDarwinApp))
		}
		//paperboat:allow-source-policy atomic-replacement owner=menubar reason=bundle-swap-with-rollback
		if err := os.Rename(trayDarwinApp, old); err != nil {
			return errors.Join(sealErr, fmt.Errorf("moving the previous menu bar app aside: %w", err))
		}
		hadOld = true
	}
	//paperboat:allow-source-policy atomic-replacement owner=menubar reason=bundle-swap-with-rollback
	if err := os.Rename(bundle, trayDarwinApp); err != nil {
		result := fmt.Errorf("placing the menu bar app: %w", err)
		if hadOld {
			//paperboat:allow-source-policy atomic-replacement owner=menubar reason=bundle-swap-with-rollback
			result = errors.Join(result, os.Rename(old, trayDarwinApp))
		}
		return errors.Join(sealErr, result)
	}
	return sealErr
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
		{"CFBundleIdentifier", trayDarwinLabel},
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
