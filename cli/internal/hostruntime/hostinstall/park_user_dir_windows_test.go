//go:build windows

package hostinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// Set-user parks the old account's user\ in root\previous-users\ in one move: a handle the old account opened before
// keeps writing into the parked tree, never into the new user\; a junction at user\ is refused and left alone; no
// user\ is nothing to park.
func TestParkWindowsUserDirMovesTheOldTreeOutOfTheNewOne(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	for _, dir := range []string{statedir.RootDir(), statedir.UserDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	note := filepath.Join(statedir.UserDir(), "note.txt")
	if err := os.WriteFile(note, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := statedir.Install{SID: "S-1-5-21-1111111111-2222222222-3333333333-1001"}
	parkedNote := filepath.Join(statedir.RootDir(), "previous-users", "*-"+previous.SID, "note.txt")

	// The old account's handle, opened before the park (sharing delete). NTFS may refuse to move a folder with an
	// open file under it: then user\ stays exactly as it was. If the move happens, the handle writes only into the
	// parked tree, never into the new account's user\.
	held, err := windows.CreateFile(windows.StringToUTF16Ptr(note), windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ParkWindowsUserDir(previous); err != nil {
		if body, readErr := os.ReadFile(note); readErr != nil || string(body) != "old" {
			t.Fatalf("a refused park changed user\\: %q %v (park: %v)", body, readErr, err)
		}
		t.Logf("park with an open file under user\\ refused, user\\ unchanged: %v", err)
	} else {
		if err := os.Mkdir(statedir.UserDir(), 0o700); err != nil { // the new account's fresh user\
			t.Fatal(err)
		}
		var written uint32
		if err := windows.WriteFile(held, []byte("late"), &written, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(note); !os.IsNotExist(err) {
			t.Fatalf("the old handle's write reached the new user\\: %v", err)
		}
		parked, err := filepath.Glob(parkedNote)
		if err != nil || len(parked) != 1 {
			t.Fatalf("parked note = %v (%v)", parked, err)
		}
		if body, err := os.ReadFile(parked[0]); err != nil || string(body) != "late" {
			t.Fatalf("the old handle wrote %q into the parked tree (%v)", body, err)
		}
		if err := os.Remove(statedir.UserDir()); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(statedir.UserDir(), 0o700); err == nil {
			_ = os.WriteFile(note, []byte("old"), 0o600)
		}
	}
	windows.CloseHandle(held)

	// With nothing open under it, user\ moves in one step and is gone from its place.
	if err := ParkWindowsUserDir(previous); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statedir.UserDir()); !os.IsNotExist(err) {
		t.Fatalf("user\\ is still there after the park: %v", err)
	}
	if parked, err := filepath.Glob(parkedNote); err != nil || len(parked) == 0 {
		t.Fatalf("parked note = %v (%v)", parked, err)
	}
	if err := os.Mkdir(statedir.UserDir(), 0o700); err != nil { // the new account's fresh user\
		t.Fatal(err)
	}

	// A junction at user\ is refused and stays in place.
	if err := os.Remove(statedir.UserDir()); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", statedir.UserDir(), target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, output)
	}
	if err := ParkWindowsUserDir(previous); err == nil {
		t.Fatal("a junction at user\\ was parked")
	}
	if !isReparsePoint(statedir.UserDir()) {
		t.Fatal("the refused junction was moved")
	}
	if err := os.Remove(statedir.UserDir()); err != nil {
		t.Fatal(err)
	}
	if err := ParkWindowsUserDir(previous); err != nil {
		t.Fatalf("no user\\ to park: %v", err)
	}
}
