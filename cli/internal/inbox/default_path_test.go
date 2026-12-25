package inbox

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/adrg/xdg"
)

// useHome makes home the account's own, without its known folders on Windows, which no variable moves.
func useHome(t *testing.T, home string) {
	t.Cleanup(xdg.Reload) // first, so it runs last: after t.Setenv put the process's own HOME back
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DOWNLOAD_DIR", "")
	xdg.Reload()
	if runtime.GOOS == "windows" {
		xdg.UserDirs.Download = filepath.Join(home, "Downloads")
	}
}

// Received files go to Paperboat in the user's Downloads, which a server or a service account may not have yet. A Mac
// guards Downloads, so nothing of it may be touched there.
func TestDefaultInboxIsInDownloads(t *testing.T) {
	home := t.TempDir()
	useHome(t, home)
	expected := filepath.Join(home, "Downloads", "Paperboat")
	if runtime.GOOS == "darwin" {
		expected = filepath.Join(home, "Paperboat", "Inbox")
	}
	path, err := DefaultPath()
	if err != nil || path != expected || DefaultBelow(home) != expected {
		t.Fatalf("default Inbox=%q, %v; want %q", path, err, expected)
	}
	data := []byte("verified default-inbox delivery")
	receiver, err := New(Config{Client: &fakeClient{data: data}, MachineID: "machine_local", SessionID: "session_1", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.Deliver(context.Background(), manifest("transfer_00000000-0000-4000-8000-00000000000e", "result.bin", data)); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(expected, "result.bin"))
	if err != nil || !bytes.Equal(actual, data) {
		t.Fatal("default Inbox did not receive verified file")
	}
	if _, err := os.Lstat(filepath.Join(home, "Downloads")); runtime.GOOS == "darwin" && !os.IsNotExist(err) {
		t.Fatal("default delivery touched the Mac's Downloads folder")
	}
}

func TestDefaultInboxFollowsTheLinuxDownloadsSetting(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("user-dirs.dirs is only on Linux")
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte("XDG_DOWNLOAD_DIR=\"$HOME/T\u00e9l\u00e9chargements/\"\n")
	if err := os.WriteFile(filepath.Join(home, ".config", "user-dirs.dirs"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	useHome(t, home)
	if path, err := DefaultPath(); err != nil || path != filepath.Join(home, "T\u00e9l\u00e9chargements", "Paperboat") {
		t.Fatalf("default Inbox=%q, %v", path, err)
	}
}
