//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// isolateTray (TestMain) keeps every test off the machine's real Run key and Start menu: the uninstall tests reach
// removeTray, which would otherwise delete the real Paperboat entries of the runner. The key below is never created.
func isolateTray(dir string) {
	trayRunKey = `Software\PaperboatTestIsolated\Run`
	trayStartMenu = func() (string, error) { return filepath.Join(dir, "tray-isolated", "Paperboat.lnk"), nil }
}

// windowsTray is the fake machine: the install folder, a private Run key under HKLM, a Start menu folder.
type windowsTray struct {
	bin, exe, link, key string
	hasDesktop          bool
}

// fakeWindowsTray needs an elevated runner (HKLM write), as the other tests of the installer do.
func fakeWindowsTray(t *testing.T, payload []byte) *windowsTray {
	t.Helper()
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required: the app's Run value is written under HKLM")
	}
	root := longPathTempDir(t)
	f := &windowsTray{
		bin:        filepath.Join(root, "Paperboat", "bin"),
		link:       filepath.Join(root, "Programs", "Paperboat.lnk"),
		key:        fmt.Sprintf(`Software\PaperboatTest\%d-%d\Run`, os.Getpid(), time.Now().UnixNano()),
		hasDesktop: true,
	}
	f.exe = filepath.Join(f.bin, "Paperboat.exe")
	for _, dir := range []string{f.bin, filepath.Dir(f.link)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	oldPath, oldKey, oldMenu, oldDesktop, oldPayload := installedBinaryPath, trayRunKey, trayStartMenu, trayHasDesktop, trayPayload
	t.Cleanup(func() {
		installedBinaryPath, trayRunKey, trayStartMenu, trayHasDesktop, trayPayload = oldPath, oldKey, oldMenu, oldDesktop, oldPayload
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, f.key)
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, filepath.Dir(f.key))
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, filepath.Dir(filepath.Dir(f.key)))
	})
	installedBinaryPath = func() string { return filepath.Join(f.bin, "pb.exe") }
	trayRunKey = f.key
	trayStartMenu = func() (string, error) { return f.link, nil }
	trayHasDesktop = func() bool { return f.hasDesktop }
	trayPayload = func() []byte { return payload }
	return f
}

func (f *windowsTray) runValue(t *testing.T) (string, bool) {
	t.Helper()
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, f.key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false
	} else if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	value, _, err := key.GetStringValue(trayRunValue)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false
	} else if err != nil {
		t.Fatal(err)
	}
	return value, true
}

func (f *windowsTray) setRunValue(t *testing.T, name, value string) {
	t.Helper()
	key, _, err := registry.CreateKey(registry.LOCAL_MACHINE, f.key, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	if err := key.SetStringValue(name, value); err != nil {
		t.Fatal(err)
	}
}

func (f *windowsTray) ensure(t *testing.T) {
	t.Helper()
	if err := EnsureTray(context.Background(), statedir.Install{}); err != nil {
		t.Fatal(err)
	}
}

func (f *windowsTray) wantNothingPlaced(t *testing.T) {
	t.Helper()
	for _, path := range []string{f.exe, f.link} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s placed: %v", path, err)
		}
	}
	if value, found := f.runValue(t); found {
		t.Errorf("Run value placed: %q", value)
	}
}

func readFileWindows(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEnsureTrayPlacesTheAppItsRunValueAndTheStartMenuShortcut(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	if TrayExecutable() != f.exe {
		t.Fatalf("TrayExecutable %q, want %q beside pb.exe", TrayExecutable(), f.exe)
	}
	f.ensure(t)
	if readFileWindows(t, f.exe) != "tray-app-1" {
		t.Fatalf("app %q", readFileWindows(t, f.exe))
	}
	// The machine's Run value starts it at every sign-in with --login (an account that turned Open at Login off quits it).
	if value, found := f.runValue(t); !found || value != `"`+f.exe+`" --login` {
		t.Fatalf("Run value %q (found %v)", value, found)
	}
	link := readFileWindows(t, f.link)
	if link != string(trayShortcut(f.exe)) {
		t.Fatal("the Start menu shortcut is not the link to the placed app")
	}
	if parsed := parseShortcut(t, []byte(link)); parsed.localBasePath != f.exe || parsed.relativePath != f.exe || parsed.workingDir != f.bin {
		t.Fatalf("shortcut points at %q (relative %q, in %q), want %q in %q", parsed.localBasePath, parsed.relativePath, parsed.workingDir, f.exe, f.bin)
	}
}

func TestEnsureTrayRewritesNothingWhenNothingChanged(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	f.ensure(t)
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, path := range []string{f.exe, f.link} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	f.ensure(t)
	for _, path := range []string{f.exe, f.link} {
		if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
			t.Errorf("%s rewritten by a second run (%v, %v)", path, info, err)
		}
	}
	if entries, _ := os.ReadDir(f.bin); len(entries) != 1 {
		t.Errorf("a second run left %d entries in the install folder", len(entries))
	}
}

func TestEnsureTrayPlacesNothingWithoutAShellOrWithoutTheBundledApp(t *testing.T) {
	t.Run("Server Core or a container: no desktop shell", func(t *testing.T) {
		f := fakeWindowsTray(t, []byte("app"))
		f.hasDesktop = false
		f.ensure(t)
		f.wantNothingPlaced(t)
	})
	t.Run("pb built without the traybundle tag", func(t *testing.T) {
		f := fakeWindowsTray(t, nil)
		f.ensure(t)
		f.wantNothingPlaced(t)
	})
}

// Leftovers of an older or interrupted placement must not stop a fresh one: a Run value for another folder, a broken
// link, a half-written staging file, an app copy moved aside.
func TestEnsureTrayOverPartialLeftoversPlacesEverythingCorrectly(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-new"))
	f.setRunValue(t, trayRunValue, `"C:\old place\Paperboat.exe" --login`)
	f.setRunValue(t, "OtherProgram", `C:\other.exe`)
	for path, data := range map[string]string{
		f.exe:          "tray-app-old",
		f.exe + ".new": "half written",
		f.link:         "not a shortcut",
		filepath.Join(f.bin, "Paperboat.old-5.exe"): "an older copy moved aside",
	} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.ensure(t)
	if readFileWindows(t, f.exe) != "tray-app-new" {
		t.Fatalf("app %q", readFileWindows(t, f.exe))
	}
	if value, _ := f.runValue(t); value != `"`+f.exe+`" --login` {
		t.Fatalf("stale Run value kept: %q", value)
	}
	if readFileWindows(t, f.link) != string(trayShortcut(f.exe)) {
		t.Fatal("broken shortcut kept")
	}
	if matches, _ := filepath.Glob(filepath.Join(f.bin, "Paperboat.*")); len(matches) != 1 || matches[0] != f.exe {
		t.Fatalf("leftover files remain beside the app: %v", matches)
	}
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, f.key, registry.QUERY_VALUE); err != nil {
		t.Fatal(err)
	} else {
		defer key.Close()
		if other, _, err := key.GetStringValue("OtherProgram"); err != nil || other != `C:\other.exe` {
			t.Fatalf("another program's Run value changed: %q %v", other, err)
		}
	}
}

func TestEnsureTrayReplacesARunningCopyByMovingItAsideAndCleansUpAfterIt(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	f.ensure(t)
	exited, stop := startRunningImage(t, f.exe) // Windows will not overwrite or delete an image that runs
	trayPayload = func() []byte { return []byte("tray-app-2") }
	f.ensure(t)
	if readFileWindows(t, f.exe) != "tray-app-2" {
		t.Fatalf("the update did not replace the app: %d bytes", len(readFileWindows(t, f.exe)))
	}
	aside, _ := filepath.Glob(filepath.Join(f.bin, "Paperboat.old-*.exe"))
	if len(aside) != 1 {
		t.Fatalf("the running copy was not kept aside: %v", aside)
	}
	select {
	case <-exited:
		t.Fatal("the running copy was ended by the update")
	default:
	}
	if _, err := os.Stat(f.exe + ".new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging file survived: %v", err)
	}
	// Once it has ended, the next start removes the copy.
	stop()
	f.ensure(t)
	if aside, _ := filepath.Glob(filepath.Join(f.bin, "Paperboat.old-*.exe")); len(aside) != 0 {
		t.Fatalf("copies moved aside survived the next placement: %v", aside)
	}
}

func TestPlaceTrayExecutableLeavesAnIdenticalAppAloneAndReplacesAStagingLeftover(t *testing.T) {
	f := fakeWindowsTray(t, nil)
	if err := placeTrayExecutable(f.exe, []byte("app")); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(f.exe, old, old); err != nil {
		t.Fatal(err)
	}
	if err := placeTrayExecutable(f.exe, []byte("app")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(f.exe); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("identical app rewritten (%v, %v)", info, err)
	}
	if err := os.WriteFile(f.exe+".new", []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := placeTrayExecutable(f.exe, []byte("app-2")); err != nil || readFileWindows(t, f.exe) != "app-2" {
		t.Fatalf("placing over a staging leftover: %v %q", err, readFileWindows(t, f.exe))
	}
	// The install folder does not exist (pb was removed under us): an error that names the step and the file.
	err := placeTrayExecutable(filepath.Join(f.bin, "missing", "Paperboat.exe"), []byte("app"))
	if err == nil || !strings.Contains(err.Error(), "writing") {
		t.Fatalf("placing into a missing folder = %v", err)
	}
}

func TestRemoveReplacedTraysRemovesOnlyTheCopiesMovedAside(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Paperboat.old-1.exe", "Paperboat.old-22.exe", "Paperboat.exe", "pb.exe", "Paperboat.old.exe", "Paperboat.old-3.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	removeReplacedTrays(dir)
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, entry := range entries {
		left = append(left, entry.Name())
	}
	if want := "Paperboat.exe Paperboat.old-3.txt Paperboat.old.exe pb.exe"; strings.Join(left, " ") != want {
		t.Fatalf("left %q, want %q", left, want)
	}
}

func TestRemoveTrayRemovesTheRunValueAndTheShortcutAndNothingElse(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	f.ensure(t)
	f.setRunValue(t, "OtherProgram", `C:\other.exe`)
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	if value, found := f.runValue(t); found {
		t.Fatalf("Run value survived: %q", value)
	}
	if _, err := os.Lstat(f.link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shortcut survived: %v", err)
	}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, f.key, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	if other, _, err := key.GetStringValue("OtherProgram"); err != nil || other != `C:\other.exe` {
		t.Fatalf("another program's Run value: %q %v", other, err)
	}
	if _, err := os.Lstat(f.exe); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the app file survived: %v", err)
	}
}

// pb install --no-menu-bar: paperboatd's next start removes the app it placed, and places nothing while it is off.
func TestEnsureTrayRemovesTheAppWhenTheInstallTurnedItOff(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	f.ensure(t)
	for range 2 { // and at every later start: nothing comes back, nothing fails
		if err := EnsureTray(context.Background(), statedir.Install{NoMenuBar: true}); err != nil {
			t.Fatal(err)
		}
		f.wantNothingPlaced(t)
	}
}

func TestRemoveTrayToleratesAnythingAlreadyGone(t *testing.T) {
	f := fakeWindowsTray(t, nil)
	// No Run key at all, no shortcut, no running app: a repeated uninstall, or an install undone before the service placed anything.
	if err := removeTray(context.Background()); err != nil {
		t.Fatalf("on a machine that never had the app: %v", err)
	}
	// The key exists but has no Paperboat value.
	f.setRunValue(t, "OtherProgram", `C:\other.exe`)
	if err := removeTray(context.Background()); err != nil {
		t.Fatalf("with the key but without the value: %v", err)
	}
}

func TestRemoveTrayEndsARunningCopyOfTheApp(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	f.ensure(t)
	exited, _ := startRunningImage(t, f.exe)
	// An update moved the running app aside; its process keeps the name it started under.
	if err := os.Rename(f.exe, filepath.Join(f.bin, "Paperboat.old-1.exe")); err != nil {
		t.Fatal(err)
	}
	f.setRunValue(t, trayRunValue, `"`+f.exe+`" --login`)
	if err := removeTray(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitImageExited(t, exited)
}

func TestEnsureTrayReportsAStartMenuFailureButStillPlacesTheApp(t *testing.T) {
	f := fakeWindowsTray(t, []byte("tray-app-1"))
	boom := errors.New("known folder unavailable")
	trayStartMenu = func() (string, error) { return "", boom }
	if err := EnsureTray(context.Background(), statedir.Install{}); !errors.Is(err, boom) {
		t.Fatalf("EnsureTray = %v, want the start menu error", err)
	}
	if readFileWindows(t, f.exe) != "tray-app-1" {
		t.Fatal("the app was not placed after the Start menu failed")
	}
	if value, found := f.runValue(t); !found || value != `"`+f.exe+`" --login` {
		t.Fatalf("Run value %q (found %v)", value, found)
	}
}
