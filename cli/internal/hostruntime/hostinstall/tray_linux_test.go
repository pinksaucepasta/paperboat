//go:build linux

package hostinstall

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// fakeLinuxTray points the app's four files and the desktop sessions at a temporary root (the installer's files are
// root-owned in real paths: fileOwner -1 keeps the test's own owner) and gives the bundled app these bytes.
func fakeLinuxTray(t *testing.T, payload []byte, desktop bool) (root string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir()) // /proc/<pid>/exe is the resolved path
	if err != nil {
		t.Fatal(err)
	}
	oldVars := [...]string{trayLinuxBinary, trayLinuxIcon, trayLinuxAutostart, trayLinuxLauncher}
	oldSessions, oldPayload, oldOwner := traySessionDirs, trayPayload, fileOwner
	t.Cleanup(func() {
		trayLinuxBinary, trayLinuxIcon, trayLinuxAutostart, trayLinuxLauncher = oldVars[0], oldVars[1], oldVars[2], oldVars[3]
		traySessionDirs, trayPayload, fileOwner = oldSessions, oldPayload, oldOwner
	})
	trayLinuxBinary = filepath.Join(root, "usr/lib/paperboat/pb-tray")
	trayLinuxIcon = filepath.Join(root, "usr/lib/paperboat/paperboat.png")
	trayLinuxAutostart = filepath.Join(root, "etc/xdg/autostart/paperboat.menubar.desktop")
	trayLinuxLauncher = filepath.Join(root, "usr/share/applications/paperboat.menubar.desktop")
	sessions := filepath.Join(root, "usr/share/wayland-sessions")
	traySessionDirs = []string{filepath.Join(root, "usr/share/xsessions"), sessions}
	trayPayload = func() []byte { return payload }
	fileOwner = -1
	if desktop {
		if err := os.MkdirAll(sessions, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sessions, "gnome.desktop"), []byte("[Desktop Entry]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// isolateTray (TestMain) keeps every test off the machine's real app files and desktop sessions.
func isolateTray(dir string) {
	trayLinuxBinary = filepath.Join(dir, "tray/usr/lib/paperboat/pb-tray")
	trayLinuxIcon = filepath.Join(dir, "tray/usr/lib/paperboat/paperboat.png")
	trayLinuxAutostart = filepath.Join(dir, "tray/etc/xdg/autostart/paperboat.menubar.desktop")
	trayLinuxLauncher = filepath.Join(dir, "tray/usr/share/applications/paperboat.menubar.desktop")
	traySessionDirs = []string{filepath.Join(dir, "tray/sessions")}
}

func trayFilesLinux() []string {
	return []string{trayLinuxBinary, trayLinuxIcon, trayLinuxAutostart, trayLinuxLauncher}
}

// placeFakeTray runs EnsureTray over a fake desktop and returns the files it placed (the callers' undo and uninstall
// tests then check they are gone).
func placeFakeTray(t *testing.T) []string {
	t.Helper()
	fakeLinuxTray(t, []byte("tray-app-1"), true)
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	return trayFilesLinux()
}

func TestEnsureTrayPlacesTheAppItsIconAndBothDesktopEntries(t *testing.T) {
	fakeLinuxTray(t, []byte("tray-app-1"), true)
	if got := TrayExecutable(); got != trayLinuxBinary {
		t.Fatalf("TrayExecutable %q, placed at %q", got, trayLinuxBinary)
	}
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, trayLinuxBinary) != "tray-app-1" || modeOf(t, trayLinuxBinary) != 0o755 {
		t.Fatalf("binary %q mode %v", readFile(t, trayLinuxBinary), modeOf(t, trayLinuxBinary))
	}
	if icon := readFile(t, trayLinuxIcon); icon != string(tray.AppIconPNG(256)) || !strings.HasPrefix(icon, "\x89PNG") || modeOf(t, trayLinuxIcon) != 0o644 {
		t.Fatalf("icon is not the 256 px app icon at 0644 (mode %v)", modeOf(t, trayLinuxIcon))
	}
	autostart, launcher := readFile(t, trayLinuxAutostart), readFile(t, trayLinuxLauncher)
	for name, entry := range map[string]string{"autostart": autostart, "launcher": launcher} {
		for _, line := range []string{"[Desktop Entry]\n", "Type=Application\n", "Name=Paperboat\n", "Icon=" + trayLinuxIcon + "\n", "Terminal=false\n"} {
			if !strings.Contains(entry, line) {
				t.Errorf("%s entry lacks %q:\n%s", name, line, entry)
			}
		}
	}
	// Only the login entry carries --login (the app quits at once for an account that turned Open at Login off) and
	// stays out of the launcher grid; the launcher entry starts the app for good.
	if !strings.Contains(autostart, "\nExec="+trayLinuxBinary+" --login\n") || !strings.Contains(autostart, "\nNoDisplay=true\n") || !strings.Contains(autostart, "X-GNOME-Autostart-enabled=true") {
		t.Errorf("autostart entry:\n%s", autostart)
	}
	if !strings.Contains(launcher, "\nExec="+trayLinuxBinary+"\n") || strings.Contains(launcher, "--login") || strings.Contains(launcher, "NoDisplay") {
		t.Errorf("launcher entry:\n%s", launcher)
	}
	for _, path := range []string{trayLinuxAutostart, trayLinuxLauncher} {
		if modeOf(t, path) != 0o644 {
			t.Errorf("%s mode %v", path, modeOf(t, path))
		}
	}
	if modeOf(t, filepath.Dir(trayLinuxBinary)).Perm() != 0o755 {
		t.Errorf("created parent mode %v, want 0755", modeOf(t, filepath.Dir(trayLinuxBinary)))
	}
}

func TestEnsureTrayRewritesNothingWhenThePayloadIsUnchanged(t *testing.T) {
	fakeLinuxTray(t, []byte("tray-app-1"), true)
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	// A rewrite replaces the file (new inode, new mtime): an old mtime that survives proves it was left alone.
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, path := range trayFilesLinux() {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range trayFilesLinux() {
		if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
			t.Errorf("%s was rewritten by a second run with the same payload (%v, %v)", path, info, err)
		}
	}
}

func TestEnsureTrayReplacesTheBinaryOfAnUpdateAndOnlyThat(t *testing.T) {
	fakeLinuxTray(t, []byte("tray-app-1"), true)
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, path := range trayFilesLinux() {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	trayPayload = func() []byte { return []byte("tray-app-2") } // the update (or a rollback) changes the carried app
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, trayLinuxBinary) != "tray-app-2" || modeOf(t, trayLinuxBinary) != 0o755 {
		t.Fatalf("binary after the update: %q mode %v", readFile(t, trayLinuxBinary), modeOf(t, trayLinuxBinary))
	}
	for _, path := range []string{trayLinuxIcon, trayLinuxAutostart, trayLinuxLauncher} {
		if info, _ := os.Stat(path); info == nil || !info.ModTime().Equal(old) {
			t.Errorf("%s was rewritten although only the binary changed", path)
		}
	}
	// And back (a rollback): the older app is placed again.
	trayPayload = func() []byte { return []byte("tray-app-1") }
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil || readFile(t, trayLinuxBinary) != "tray-app-1" {
		t.Fatalf("rollback: %q %v", readFile(t, trayLinuxBinary), err)
	}
}

func TestEnsureTrayPlacesNothingWithoutADesktopOrWithoutTheBundledApp(t *testing.T) {
	for name, test := range map[string]struct {
		payload []byte
		desktop bool
		prepare func(t *testing.T)
	}{
		"no display manager sessions": {payload: []byte("app")},
		"sessions folder holds no .desktop session": {payload: []byte("app"), prepare: func(t *testing.T) {
			if err := os.MkdirAll(traySessionDirs[0], 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(traySessionDirs[0], "README"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		"pb built without the traybundle tag (nil payload)": {desktop: true},
		"empty payload": {payload: []byte{}, desktop: true},
		"nil payload on a server with no desktop either": {},
	} {
		t.Run(name, func(t *testing.T) {
			root := fakeLinuxTray(t, test.payload, test.desktop)
			if test.prepare != nil {
				test.prepare(t)
			}
			if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
				t.Fatal(err)
			}
			for _, path := range trayFilesLinux() {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s placed: %v", path, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(root, "usr/lib")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a folder was created for an app that is not placed: %v", err)
			}
		})
	}
}

func TestEnsureTrayFindsAnXSessionToo(t *testing.T) {
	fakeLinuxTray(t, []byte("app"), false)
	if err := os.MkdirAll(traySessionDirs[0], 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(traySessionDirs[0], "xfce.desktop"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil || !linuxHasDesktop() {
		t.Fatalf("EnsureTray %v, desktop %v", err, linuxHasDesktop())
	}
	if readFile(t, trayLinuxBinary) != "app" {
		t.Fatal("the app was not placed on an X11 desktop")
	}
}

func TestRemoveTrayRemovesEverythingAndToleratesWhatIsAlreadyGone(t *testing.T) {
	files := placeFakeTray(t)
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived: %v", path, err)
		}
	}
	if _, err := os.Lstat(filepath.Dir(trayLinuxBinary)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the emptied app folder survived: %v", err)
	}
	// Twice (a repeated uninstall, or an install undone before the service placed anything) is not an error.
	if err := removeTray(context.Background()); err != nil {
		t.Fatalf("second removal: %v", err)
	}
	// Half gone: only the launcher entry is left.
	if err := os.MkdirAll(filepath.Dir(trayLinuxLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trayLinuxLauncher, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(trayLinuxLauncher); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the leftover launcher entry survived: %v", err)
	}
}

func TestRemoveTrayKeepsAFolderThatHoldsSomethingElse(t *testing.T) {
	placeFakeTray(t)
	foreign := filepath.Join(filepath.Dir(trayLinuxBinary), "pb")
	if err := os.WriteFile(foreign, []byte("the pb binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readFile(t, foreign) != "the pb binary" {
		t.Fatal("removing the app touched a file it did not place")
	}
	if _, err := os.Lstat(trayLinuxBinary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the app binary survived: %v", err)
	}
}

// One path that cannot be removed must not stop the rest: the other files go and the error names the path.
func TestRemoveTrayRemovesTheRestAndNamesTheFileItCouldNotRemove(t *testing.T) {
	files := placeFakeTray(t)
	blocker := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	trayLinuxAutostart = filepath.Join(blocker, "paperboat.menubar.desktop") // removing below a regular file: ENOTDIR
	err := removeTray(context.Background())
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), trayLinuxAutostart) {
		t.Fatalf("removal error = %v, want ENOTDIR naming %s", err, trayLinuxAutostart)
	}
	for _, path := range []string{files[0], files[1], files[3]} {
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s survived another file's failure: %v", path, statErr)
		}
	}
}

func TestRemoveTrayStopsEveryRunningCopyAndNothingElse(t *testing.T) {
	placeFakeTray(t)
	ours := startSleeper(t, trayLinuxBinary) // a copy of this test binary now runs as the placed app
	foreign := startSleeper(t, "")           // another program of the same account: this test binary's own path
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
		t.Fatal("the running copy of the app was not stopped: it would show \"Paperboat isn't available\" until its account logs out")
	}
	if err := syscall.Kill(foreign.Process.Pid, 0); err != nil {
		t.Fatalf("an unrelated process of the account was stopped: %v", err)
	}
	if _, err := os.Lstat(trayLinuxBinary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the app binary survived: %v", err)
	}
}

// The user's rule: whatever an interrupted install or uninstall leaves behind must be harmless to a fresh install.
func TestEnsureTrayOverPartialLeftoversPlacesEverythingCorrectly(t *testing.T) {
	fakeLinuxTray(t, []byte("tray-app-new"), true)
	// An older app, a login entry of an older shape, a half-written temporary file of a killed run, and no icon or launcher.
	for path, data := range map[string]string{
		trayLinuxBinary:    "tray-app-old",
		trayLinuxAutostart: "[Desktop Entry]\nExec=/somewhere/else\n",
		filepath.Join(filepath.Dir(trayLinuxBinary), ".pb-tray.tmp"): "partial",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, trayLinuxBinary) != "tray-app-new" || modeOf(t, trayLinuxBinary) != 0o755 {
		t.Fatalf("binary over leftovers: %q mode %v", readFile(t, trayLinuxBinary), modeOf(t, trayLinuxBinary))
	}
	if !bytes.Equal([]byte(readFile(t, trayLinuxAutostart)), trayDesktopEntry(trayLinuxBinary, trayLinuxIcon, true)) || modeOf(t, trayLinuxAutostart) != 0o644 {
		t.Fatalf("autostart over a stale entry: %q mode %v", readFile(t, trayLinuxAutostart), modeOf(t, trayLinuxAutostart))
	}
	for _, path := range []string{trayLinuxIcon, trayLinuxLauncher} {
		if len(readFile(t, path)) == 0 {
			t.Errorf("%s not placed over the leftovers", path)
		}
	}
	// And the removal after that leaves nothing of the app (the foreign temporary file keeps its folder).
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range trayFilesLinux() {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived: %v", path, err)
		}
	}
}

// A symlink where a file belongs is never written through: that entry fails, names its path, and the others are
// still placed.
func TestEnsureTrayDoesNotWriteThroughASymlinkAndStillPlacesTheRest(t *testing.T) {
	fakeLinuxTray(t, []byte("tray-app-1"), true)
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(trayLinuxAutostart), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, trayLinuxAutostart); err != nil {
		t.Fatal(err)
	}
	err := EnsureTray(context.Background(), statedir.Install{})
	if err == nil || !strings.Contains(err.Error(), trayLinuxAutostart) {
		t.Fatalf("EnsureTray over a symlink = %v, want an error naming %s", err, trayLinuxAutostart)
	}
	if readFile(t, victim) != "not ours" {
		t.Fatal("the symlink's target was overwritten")
	}
	for _, path := range []string{trayLinuxBinary, trayLinuxIcon, trayLinuxLauncher} {
		if readFile(t, path) == "" {
			t.Errorf("%s not placed after another entry failed", path)
		}
	}
}

func TestWriteTrayFileReportsWhetherItWroteAndCreatesParents(t *testing.T) {
	fileOwnerOld := fileOwner
	fileOwner = -1
	t.Cleanup(func() { fileOwner = fileOwnerOld })
	path := filepath.Join(t.TempDir(), "a", "b", "file")
	if wrote, err := writeTrayFile(path, []byte("one"), 0o640); err != nil || !wrote {
		t.Fatalf("first write: %v %v", wrote, err)
	}
	if wrote, err := writeTrayFile(path, []byte("one"), 0o640); err != nil || wrote {
		t.Fatalf("same content: wrote %v, err %v", wrote, err)
	}
	if wrote, err := writeTrayFile(path, []byte("two"), 0o640); err != nil || !wrote || readFile(t, path) != "two" {
		t.Fatalf("changed content: %v %v %q", wrote, err, readFile(t, path))
	}
	if modeOf(t, path).Perm() != 0o640 || modeOf(t, filepath.Dir(path)).Perm() != 0o755 {
		t.Fatalf("file mode %v, parent mode %v", modeOf(t, path), modeOf(t, filepath.Dir(path)))
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("an atomic write left %d entries beside the file", len(entries))
	}
	// A parent that is a regular file: the error names the step and the folder.
	if _, err := writeTrayFile(filepath.Join(path, "x", "y"), []byte("z"), 0o644); err == nil || !strings.Contains(err.Error(), "creating") {
		t.Fatalf("write below a regular file = %v", err)
	}
}

// Folders the placement creates are open to every account under paperboatd's umask (077).
func TestTrayFoldersAreOpenToEveryAccountUnderARootUmask(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "etc", "xdg", "autostart")
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	if err := makeTrayDir(dir); err != nil {
		t.Fatal(err)
	}
	for path := dir; path != filepath.Dir(filepath.Dir(filepath.Dir(dir))); path = filepath.Dir(path) {
		if mode := modeOf(t, path).Perm(); mode != 0o755 {
			t.Errorf("%s mode %v, want 0755", path, mode)
		}
	}
}
