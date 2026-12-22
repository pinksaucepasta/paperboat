//go:build darwin

package hostinstall

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// isolateTray (TestMain) keeps every test off the Mac's real /Applications, LaunchAgents and launchctl.
func isolateTray(dir string) {
	trayDarwinApp = filepath.Join(dir, "tray/Applications/Paperboat.app")
	trayDarwinAgent = filepath.Join(dir, "tray/LaunchAgents/"+trayDarwinLabel+".plist")
	trayDarwinConsole = func() int { return 0 }
	trayRun = func(context.Context, string, ...string) error { return nil }
}

// darwinTray is the fake Mac: where the app and the login item are, who sits at the screen, and what the commands
// were (with whether the login item's file existed when each ran).
type darwinTray struct {
	root     string
	console  int
	commands []string
	failures map[string]error // by command name, e.g. "/usr/bin/codesign"
	agentAt  map[string]bool  // command line -> the login item file existed when it ran
}

func fakeDarwinTray(t *testing.T, payload []byte, console int) *darwinTray {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &darwinTray{root: root, console: console, failures: map[string]error{}, agentAt: map[string]bool{}}
	oldApp, oldAgent, oldConsole, oldRun := trayDarwinApp, trayDarwinAgent, trayDarwinConsole, trayRun
	oldPayload, oldOwner, oldVersion := trayPayload, fileOwner, buildinfo.Version
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run")))
	t.Cleanup(func() {
		trayDarwinApp, trayDarwinAgent, trayDarwinConsole, trayRun = oldApp, oldAgent, oldConsole, oldRun
		trayPayload, fileOwner, buildinfo.Version = oldPayload, oldOwner, oldVersion
	})
	trayDarwinApp = filepath.Join(root, "Applications", "Paperboat.app")
	trayDarwinAgent = filepath.Join(root, "LaunchAgents", trayDarwinLabel+".plist")
	for _, dir := range []string{filepath.Dir(trayDarwinApp), statedir.RootDir()} { // both are there on a Mac with pb
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	trayDarwinConsole = func() int { return f.console }
	trayRun = func(_ context.Context, name string, args ...string) error {
		line := strings.Join(append([]string{name}, args...), " ")
		f.commands = append(f.commands, line)
		f.agentAt[line] = exists(trayDarwinAgent)
		if name == "/usr/bin/codesign" && f.failures[name] == nil { // the seal, written as codesign does (umask applies)
			bundle := args[len(args)-1]
			if err := os.MkdirAll(filepath.Join(bundle, "Contents", "_CodeSignature"), 0o777); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(bundle, "Contents", "_CodeSignature", "CodeResources"), []byte("seal"), 0o666)
		}
		return f.failures[name]
	}
	trayPayload = func() []byte { return payload }
	fileOwner = -1
	buildinfo.Version = "2026.12.17.0"
	return f
}

func (f *darwinTray) ensure(t *testing.T) error {
	t.Helper()
	f.commands = nil
	return EnsureTray(context.Background(), statedir.Install{})
}

func (f *darwinTray) files() []string {
	contents := filepath.Join(trayDarwinApp, "Contents")
	return []string{trayDarwinExecutable(), filepath.Join(contents, "Info.plist"), filepath.Join(contents, "Resources", "Paperboat.icns"), trayDarwinAgent}
}

func placeFakeTray(t *testing.T) []string {
	t.Helper()
	base, run := statedir.Base(), statedir.RunDir()
	f := fakeDarwinTray(t, []byte("tray-app-1"), 0)
	if err := f.ensure(t); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(statedir.SetBaseForTest(base, run)) // the caller's state decides whether pb was installed before
	return append(f.files(), trayDarwinApp)
}

func wellFormedXML(t *testing.T, text string) {
	t.Helper()
	decoder := xml.NewDecoder(strings.NewReader(text))
	for {
		if _, err := decoder.Token(); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			t.Fatalf("not well-formed XML (%v):\n%s", err, text)
		}
	}
}

func TestEnsureTrayPlacesTheBundleItsIconAndTheLoginItem(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-1"), 0)
	if TrayExecutable() != filepath.Join(trayDarwinApp, "Contents", "MacOS", "Paperboat") {
		t.Fatalf("TrayExecutable %q", TrayExecutable())
	}
	if err := f.ensure(t); err != nil {
		t.Fatal(err)
	}
	if readFile(t, trayDarwinExecutable()) != "tray-app-1" || modeOf(t, trayDarwinExecutable()) != 0o755 {
		t.Fatalf("executable %q mode %v", readFile(t, trayDarwinExecutable()), modeOf(t, trayDarwinExecutable()))
	}
	info, icon, agent := readFile(t, f.files()[1]), readFile(t, f.files()[2]), readFile(t, trayDarwinAgent)
	wellFormedXML(t, info)
	wellFormedXML(t, agent)
	for _, want := range []string{
		"<key>LSUIElement</key>\n\t<true/>",
		"<key>CFBundleIdentifier</key>\n\t<string>com.pinksaucepasta.paperboat-menu</string>",
		"<key>CFBundleExecutable</key>\n\t<string>Paperboat</string>",
		"<key>CFBundleIconFile</key>\n\t<string>Paperboat</string>",
		"<key>CFBundlePackageType</key>\n\t<string>APPL</string>",
		"<key>CFBundleShortVersionString</key>\n\t<string>2026.12.17.0</string>",
		"<key>CFBundleVersion</key>\n\t<string>2026.12.17.0</string>",
	} {
		if !strings.Contains(info, want) {
			t.Errorf("Info.plist lacks %q:\n%s", want, info)
		}
	}
	if icon != string(tray.AppIconICNS()) || !strings.HasPrefix(icon, "icns") {
		t.Errorf("Paperboat.icns is not the app icon (%d bytes)", len(icon))
	}
	for _, want := range []string{
		"<key>Label</key>\n\t<string>com.pinksaucepasta.paperboat-menu</string>",
		"<string>" + trayDarwinExecutable() + "</string>\n\t\t<string>--login</string>",
		"<key>LimitLoadToSessionType</key>\n\t<string>Aqua</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>", // restart after a crash, stay quit after Quit (exit 0)
	} {
		if !strings.Contains(agent, want) {
			t.Errorf("LaunchAgent lacks %q:\n%s", want, agent)
		}
	}
	for _, path := range f.files()[1:] {
		if modeOf(t, path) != 0o644 {
			t.Errorf("%s mode %v, want 0644", path, modeOf(t, path))
		}
	}
}

func TestTrayPlistsEscapeWhatIsNotXML(t *testing.T) {
	info := string(trayInfoPlist(`1.0&<x>`))
	wellFormedXML(t, info)
	if !strings.Contains(info, "<string>1.0&amp;&lt;x&gt;</string>") {
		t.Fatalf("version not escaped:\n%s", info)
	}
	agent := string(trayLaunchAgent(`/Apps/A&B <1>/Paperboat`))
	wellFormedXML(t, agent)
	if !strings.Contains(agent, "<string>/Apps/A&amp;B &lt;1&gt;/Paperboat</string>") {
		t.Fatalf("executable not escaped:\n%s", agent)
	}
}

func TestEnsureTraySealsTheBundleOnlyWhenSomethingChanged(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-1"), 0)
	sign := "/usr/bin/codesign --force --sign - " + filepath.Join(statedir.RootDir(), "menu-bar", "Paperboat.app")
	if err := f.ensure(t); err != nil || len(f.commands) != 1 || f.commands[0] != sign {
		t.Fatalf("first run: %v, commands %q, want exactly %q", err, f.commands, sign)
	}
	if err := f.ensure(t); err != nil || len(f.commands) != 0 {
		t.Fatalf("second run with the same app: %v, commands %q", err, f.commands)
	}
	trayPayload = func() []byte { return []byte("tray-app-2") } // an update, or a rollback
	if err := f.ensure(t); err != nil || len(f.commands) != 1 || f.commands[0] != sign || readFile(t, trayDarwinExecutable()) != "tray-app-2" {
		t.Fatalf("update: %v, commands %q, executable %q", err, f.commands, readFile(t, trayDarwinExecutable()))
	}
	buildinfo.Version = "2026.12.18.0" // the same app in a new release: only Info.plist changes, and it must be sealed again
	if err := f.ensure(t); err != nil || len(f.commands) != 1 || f.commands[0] != sign || !strings.Contains(readFile(t, f.files()[1]), "2026.12.18.0") {
		t.Fatalf("version change: %v, commands %q", err, f.commands)
	}
	if err := os.Remove(f.files()[2]); err != nil { // a lost icon is restored and sealed again
		t.Fatal(err)
	}
	if err := f.ensure(t); err != nil || len(f.commands) != 1 || f.commands[0] != sign || readFile(t, f.files()[2]) != string(tray.AppIconICNS()) {
		t.Fatalf("missing icon: %v, commands %q", err, f.commands)
	}
}

func TestEnsureTrayLoadsTheLoginItemOnlyWhenItIsNewAndSomeoneIsAtTheScreen(t *testing.T) {
	bootstrap := func(uid string) string { return "/bin/launchctl bootstrap gui/" + uid + " " + trayDarwinAgent }
	t.Run("new login item, account at the screen", func(t *testing.T) {
		f := fakeDarwinTray(t, []byte("app"), 501)
		if err := f.ensure(t); err != nil || f.commands[len(f.commands)-1] != bootstrap("501") {
			t.Fatalf("%v, commands %q", err, f.commands)
		}
		if !f.agentAt[bootstrap("501")] {
			t.Fatal("launchctl ran before the LaunchAgent file was written")
		}
		// Later starts (an update) leave it to launchd: loading an item that is already loaded is not repeated.
		trayPayload = func() []byte { return []byte("app-2") }
		if err := f.ensure(t); err != nil || strings.Contains(strings.Join(f.commands, "|"), "launchctl") {
			t.Fatalf("second run: %v, commands %q", err, f.commands)
		}
	})
	t.Run("nobody logged in", func(t *testing.T) {
		f := fakeDarwinTray(t, []byte("app"), 0)
		if err := f.ensure(t); err != nil || strings.Contains(strings.Join(f.commands, "|"), "launchctl") {
			t.Fatalf("%v, commands %q", err, f.commands)
		}
	})
	t.Run("login item left by an earlier install", func(t *testing.T) {
		f := fakeDarwinTray(t, []byte("app"), 501)
		if err := os.MkdirAll(filepath.Dir(trayDarwinAgent), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(trayDarwinAgent, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.ensure(t); err != nil || strings.Contains(strings.Join(f.commands, "|"), "launchctl") {
			t.Fatalf("%v, commands %q", err, f.commands)
		}
		if got := readFile(t, trayDarwinAgent); got != string(trayLaunchAgent(trayDarwinExecutable())) || modeOf(t, trayDarwinAgent) != 0o644 {
			t.Fatalf("stale login item not replaced: %q mode %v", got, modeOf(t, trayDarwinAgent))
		}
	})
}

// A refused seal or a refused load is reported (or ignored, for the load) but never leaves the app half placed.
func TestEnsureTrayStillPlacesTheLoginItemWhenTheSealFails(t *testing.T) {
	f := fakeDarwinTray(t, []byte("app"), 501)
	f.failures["/usr/bin/codesign"] = errors.New("codesign: no identity")
	f.failures["/bin/launchctl"] = errors.New("Bootstrap failed: 5")
	err := f.ensure(t)
	if err == nil || !strings.Contains(err.Error(), "no identity") {
		t.Fatalf("a failed seal must be reported, got %v", err)
	}
	if strings.Contains(err.Error(), "Bootstrap failed") {
		t.Fatalf("a login item that is already loaded is fine, but the error says %v", err)
	}
	if readFile(t, trayDarwinAgent) == "" || len(f.commands) != 2 {
		t.Fatalf("login item %q, commands %q: the seal failure must not stop the rest", readFile(t, trayDarwinAgent), f.commands)
	}
}

func TestEnsureTrayPlacesNothingWithoutTheBundledApp(t *testing.T) {
	for name, payload := range map[string][]byte{"nil (pb built without the traybundle tag)": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			f := fakeDarwinTray(t, payload, 501)
			if err := f.ensure(t); err != nil || len(f.commands) != 0 {
				t.Fatalf("%v, commands %q", err, f.commands)
			}
			for _, path := range []string{trayDarwinApp, trayDarwinAgent} {
				if exists(path) {
					t.Errorf("%s placed", path)
				}
			}
		})
	}
}

func TestEnsureTrayOverPartialLeftoversPlacesEverythingCorrectly(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-new"), 501)
	// What a killed run or an old install leaves: a bundle with a stale Info.plist and no executable or icon, a login
	// item of another shape.
	contents := filepath.Join(trayDarwinApp, "Contents")
	for path, data := range map[string]string{
		filepath.Join(contents, "Info.plist"): "<plist>old</plist>",
		trayDarwinAgent:                       "old",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.ensure(t); err != nil {
		t.Fatal(err)
	}
	if readFile(t, trayDarwinExecutable()) != "tray-app-new" || modeOf(t, trayDarwinExecutable()) != 0o755 {
		t.Fatal("executable not placed over the leftovers")
	}
	if got := readFile(t, f.files()[1]); got != string(trayInfoPlist(buildinfo.Version)) {
		t.Fatalf("stale Info.plist kept: %q", got)
	}
	if readFile(t, f.files()[2]) != string(tray.AppIconICNS()) || readFile(t, trayDarwinAgent) != string(trayLaunchAgent(trayDarwinExecutable())) {
		t.Fatal("icon or login item not placed over the leftovers")
	}
	if len(f.commands) != 1 || !strings.HasPrefix(f.commands[0], "/usr/bin/codesign ") {
		t.Fatalf("commands %q: the bundle is sealed, and an item that already existed is not loaded again", f.commands)
	}
}

func TestRemoveTrayUnloadsTheLoginItemThenRemovesTheAgentAndTheBundle(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-1"), 501)
	if err := f.ensure(t); err != nil {
		t.Fatal(err)
	}
	files := append(f.files(), trayDarwinApp)
	f.commands = nil
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	bootout := "/bin/launchctl bootout gui/501/com.pinksaucepasta.paperboat-menu"
	if len(f.commands) != 1 || f.commands[0] != bootout {
		t.Fatalf("commands %q, want only %q", f.commands, bootout)
	}
	if !f.agentAt[bootout] {
		t.Fatal("the login item's file was gone before it was unloaded: launchd would start the app again")
	}
	assertTrayGone(t, files)
	// Again, with nobody at the screen and everything gone: nothing to unload, nothing to remove, no error.
	f.console, f.commands = 0, nil
	if err := removeTray(context.Background()); err != nil || len(f.commands) != 0 {
		t.Fatalf("second removal: %v, commands %q", err, f.commands)
	}
}

func TestRemoveTrayRemovesWhatIsLeftEvenWhenTheUnloadFails(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-1"), 501)
	if err := f.ensure(t); err != nil {
		t.Fatal(err)
	}
	f.failures["/bin/launchctl"] = errors.New("Boot-out failed: 3: No such process")
	if err := removeTray(context.Background()); err != nil {
		t.Fatalf("an item that was not loaded is not an error: %v", err)
	}
	assertTrayGone(t, []string{trayDarwinApp, trayDarwinAgent})
}

// Something that is not a bundle at the app's path (a file, or a link to a folder with someone's data) is reported
// and left alone; the login item still goes.
func TestRemoveTrayLeavesAnythingThatIsNotThePaperboatBundle(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T) (keep string){
		"regular file": func(t *testing.T) string {
			if err := os.WriteFile(trayDarwinApp, []byte("mine"), 0o644); err != nil {
				t.Fatal(err)
			}
			return trayDarwinApp
		},
		"symlink to a folder": func(t *testing.T) string {
			target := filepath.Join(t.TempDir(), "data")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, "important"), []byte("mine"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, trayDarwinApp); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(target, "important")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fakeDarwinTray(t, []byte("app"), 0)
			for _, dir := range []string{filepath.Dir(trayDarwinApp), filepath.Dir(trayDarwinAgent)} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(trayDarwinAgent, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			keep := plant(t)
			err := removeTray(context.Background())
			if err == nil || !strings.Contains(err.Error(), "is not the Paperboat app; left in place") {
				t.Fatalf("removal = %v", err)
			}
			if readFile(t, keep) != "mine" {
				t.Fatal("something that is not the bundle was removed or changed")
			}
			assertTrayGone(t, []string{trayDarwinAgent})
		})
	}
}

func TestRemoveTrayStopsEveryRunningCopyAndNothingElse(t *testing.T) {
	placeFakeTray(t)
	ours := startSleeper(t, trayDarwinExecutable()) // a copy of this test binary now runs as the placed app
	foreign := startSleeper(t, "")
	exited := make(chan error, 1)
	go func() { exited <- ours.Wait() }()
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		if status, ok := ours.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
			t.Fatalf("the running app ended with %v, want SIGTERM", ours.ProcessState)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the running copy of the app was not stopped")
	}
	if err := syscall.Kill(foreign.Process.Pid, 0); err != nil {
		t.Fatalf("an unrelated process of the account was stopped: %v", err)
	}
}

// Every admin can write to /Applications: nothing but the finished app is ever there while root builds and seals it.
func TestEnsureTrayBuildsTheAppOutsideApplications(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-1"), 0)
	run, sealed := trayRun, false
	trayRun = func(ctx context.Context, name string, args ...string) error {
		if name == "/usr/bin/codesign" {
			sealed = true
			entries, err := os.ReadDir(filepath.Dir(trayDarwinApp))
			if bundle := args[len(args)-1]; err != nil || len(entries) != 0 || !strings.HasPrefix(bundle, statedir.RootDir()+"/") {
				t.Errorf("sealing %s with %v in Applications (%v)", bundle, entries, err)
			}
		}
		return run(ctx, name, args...)
	}
	if err := f.ensure(t); err != nil || !sealed || !exists(trayDarwinExecutable()) {
		t.Fatalf("placing the app: %v, sealed %v", err, sealed)
	}
}

// paperboatd runs with umask 077: the bundle's folders and files must still be open to every account, or launchd
// cannot start the app for the person at the screen (EX_CONFIG, found on a real Mac).
func TestEnsureTrayOpensTheBundleToEveryAccountUnderARootUmask(t *testing.T) {
	f := fakeDarwinTray(t, []byte("tray-app-1"), 0)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	if err := f.ensure(t); err != nil {
		t.Fatal(err)
	}
	contents := filepath.Join(trayDarwinApp, "Contents")
	for _, dir := range []string{trayDarwinApp, contents, filepath.Join(contents, "MacOS"), filepath.Join(contents, "Resources")} {
		if mode := modeOf(t, dir).Perm(); mode != 0o755 {
			t.Errorf("%s mode %v, want 0755", dir, mode)
		}
	}
	if mode := modeOf(t, trayDarwinExecutable()); mode != 0o755 {
		t.Errorf("executable mode %v, want 0755", mode)
	}
	if exists(filepath.Join(statedir.RootDir(), "menu-bar")) {
		t.Error("the staging folder was left behind")
	}
	if mode := modeOf(t, filepath.Join(contents, "_CodeSignature", "CodeResources")); mode != 0o644 {
		t.Errorf("the seal codesign wrote is mode %v, want 0644", mode)
	}
	// A bundle left with closed folders (an earlier build) is placed again.
	if err := os.Chmod(contents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.ensure(t); err != nil || len(f.commands) != 1 || modeOf(t, contents).Perm() != 0o755 {
		t.Fatalf("closed leftover: %v, commands %q, mode %v", err, f.commands, modeOf(t, contents))
	}
}
