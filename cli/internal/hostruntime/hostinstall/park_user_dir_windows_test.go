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

// Set-user parks the old account's user\ at root\parked\user in one move: a handle the old account opened before
// keeps writing into the parked tree, never into the new user\; only the latest parked tree is kept, and deleting
// the one before never follows a junction in it; a junction at user\ is refused and left alone; no user\ is nothing
// to park.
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
	parkedNote := filepath.Join(statedir.RootDir(), "parked", "user", "note.txt")

	// The old account's handle, opened before the park (sharing delete). NTFS may refuse to move a folder with an
	// open file under it: then user\ stays exactly as it was. If the move happens, the handle writes only into the
	// parked tree, never into the new account's user\.
	held, err := windows.CreateFile(windows.StringToUTF16Ptr(note), windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ParkWindowsUserDir(); err != nil {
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
		if body, err := os.ReadFile(parkedNote); err != nil || string(body) != "late" {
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
	if err := ParkWindowsUserDir(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statedir.UserDir()); !os.IsNotExist(err) {
		t.Fatalf("user\\ is still there after the park: %v", err)
	}
	if body, err := os.ReadFile(parkedNote); err != nil || string(body) != "old" {
		t.Fatalf("parked note = %q (%v)", body, err)
	}

	// The next set-user keeps only its own parked tree; the junction in the one it deletes goes, its target stays.
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, generation := range []string{"second", "third"} {
		if err := os.Mkdir(statedir.UserDir(), 0o700); err != nil { // the new account's fresh user\
			t.Fatal(err)
		}
		if err := os.WriteFile(note, []byte(generation), 0o600); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(statedir.UserDir(), "link"), outside).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, output)
		}
		if err := ParkWindowsUserDir(); err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(parkedNote); err != nil || string(body) != generation {
			t.Fatalf("parked note = %q (%v), want the latest tree (%s)", body, err, generation)
		}
		if body, err := os.ReadFile(keep); err != nil || string(body) != "keep" {
			t.Fatalf("deleting the previous parked tree reached through its junction: %q %v", body, err)
		}
	}
	if err := os.Mkdir(statedir.UserDir(), 0o700); err != nil {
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
	if err := ParkWindowsUserDir(); err == nil {
		t.Fatal("a junction at user\\ was parked")
	}
	if !isReparsePoint(statedir.UserDir()) {
		t.Fatal("the refused junction was moved")
	}
	if err := os.Remove(statedir.UserDir()); err != nil {
		t.Fatal(err)
	}
	if err := ParkWindowsUserDir(); err != nil {
		t.Fatalf("no user\\ to park: %v", err)
	}
}

// A user\ found at start that was not made for the recorded account (another account's access list, left by a
// set-user cut short or planted) is parked, never adopted; the recorded account's own user\ is kept.
func TestPrepareDirsParksAUserDirOfAnotherAccount(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	scratch := t.TempDir() // folders PrepareDirs creates itself, so Administrators own them
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "base"), filepath.Join(scratch, "run")))
	const other = "S-1-5-21-1111111111-2222222222-3333333333-1002"
	record := statedir.Install{SID: testSID}
	if err := PrepareWindowsStateDirs(statedir.Install{SID: other}); err != nil { // the other account's layout
		t.Fatal(err)
	}
	note := filepath.Join(statedir.UserDir(), "note.txt")
	if err := os.WriteFile(note, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(statedir.RootDir(), "parked", "user", "note.txt")); err != nil || string(body) != "other" {
		t.Fatalf("the other account's tree was not parked: %q %v", body, err)
	}
	if _, err := os.Stat(note); !os.IsNotExist(err) {
		t.Fatalf("the other account's file is in the recorded account's user\\: %v", err)
	}
	handle, err := openWindowsDirectoryNoFollow(statedir.UserDir(), windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	ours, err := windowsUserDirIsFor(handle, record.SID)
	windows.CloseHandle(handle)
	if err != nil || !ours {
		t.Fatalf("the fresh user\\ is not the recorded account's: %v %v", ours, err)
	}

	// The recorded account's own user\ stays where it is, with its files.
	if err := os.WriteFile(note, []byte("ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(note); err != nil || string(body) != "ours" {
		t.Fatalf("the recorded account's user\\ was not kept: %q %v", body, err)
	}
}
