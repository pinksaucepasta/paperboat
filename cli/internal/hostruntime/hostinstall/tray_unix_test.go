//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// trayTestHost is a test host of this platform (macOS names its job file as launchd does).
func trayTestHost(t *testing.T) unixHost {
	t.Helper()
	h, _ := testHost(t, runtime.GOOS)
	if runtime.GOOS == "darwin" {
		h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	}
	return h
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

func assertTrayGone(t *testing.T, files []string) {
	t.Helper()
	for _, path := range files {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived: %v", path, err)
		}
	}
}

func assertTrayPresent(t *testing.T, files []string) {
	t.Helper()
	for _, path := range files {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
}

// A first install that fails takes the app away again: the started service may already have placed it
// (paperboatd_unix.go: the "menu bar app" undo, registered only for a fresh state directory).
func TestAFailedFirstInstallRemovesTheMenuBarApp(t *testing.T) {
	h := trayTestHost(t)
	files := placeFakeTray(t)
	h.ready = func(context.Context) error { return errors.New("host child not ready") }
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err == nil {
		t.Fatal("an install whose service never became ready succeeded")
	}
	assertTrayGone(t, files)
}

// A failed update keeps what the machine had: the app of the installation that stays belongs to it.
func TestAFailedUpdateKeepsTheMenuBarApp(t *testing.T) {
	h := trayTestHost(t)
	installed(t, h)
	files := placeFakeTray(t)
	waited := 0
	h.ready = func(context.Context) error {
		waited++
		return errors.New("host child not ready")
	}
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err == nil {
		t.Fatal("an update whose service never became ready succeeded")
	}
	if waited == 0 {
		t.Fatal("the update never reached the readiness wait, so this proves nothing about its undo")
	}
	assertTrayPresent(t, files)
}

func TestUninstallRemovesTheMenuBarApp(t *testing.T) {
	h := trayTestHost(t)
	installed(t, h)
	files := placeFakeTray(t)
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertTrayGone(t, files)
}

// Uninstall of a machine that never had the app (no desktop, or pb without the bundled app) is not an error.
func TestUninstallWithoutAMenuBarAppSucceeds(t *testing.T) {
	h := trayTestHost(t)
	installed(t, h)
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// pb install --no-menu-bar: paperboatd's next start removes the app it placed, and places nothing while it is off.
func TestEnsureTrayRemovesTheAppWhenTheInstallTurnedItOff(t *testing.T) {
	files := placeFakeTray(t)
	for range 2 { // and at every later start: nothing comes back, nothing fails
		if err := EnsureTray(context.Background(), statedir.Install{NoMenuBar: true}); err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s survived: %v", path, err)
			}
		}
	}
}
