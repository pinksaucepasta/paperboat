//go:build windows

package hostinstall

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// Every paperboatd start prepares user\ again, and the login user decides what is inside it. Preparing only re-owns
// what another account owns there, and never changes: a file outside the tree that a hard link in user\ names (user\'s inheritable DACL, set with
// SetSecurityInfo, was propagated into it), not a received file with a second link inside the tree, not a shared lock
// directory's exact DACL, and not a file's contents.
func TestPrepareWindowsStateDirsLeavesUserFilesAlone(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	scratch := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "base"), filepath.Join(scratch, "run")))
	record := statedir.Install{SID: testSID}
	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatal(err)
	}
	user := statedir.UserDir()

	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := userTreeTestDescriptor(t, outside)
	if control, _, err := before.Control(); err != nil || control&windows.SE_DACL_PROTECTED != 0 {
		t.Fatalf("fixture: the outside file must inherit its access list (control %#x, %v)", control, err)
	}
	if err := os.Link(outside, filepath.Join(user, "planted")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}

	received := filepath.Join(user, "file-transfers", "received.txt")
	if err := os.MkdirAll(filepath.Dir(received), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(received, []byte("received through pb send"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(received, filepath.Join(user, "inbox-received.txt")); err != nil {
		t.Fatal(err)
	}

	lock := filepath.Join(user, "profile"+config.SharedLockDirectorySuffix)
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDACL := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + testSID + ")"
	descriptor, err := windows.SecurityDescriptorFromString(lockDACL)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(lock, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}

	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatalf("preparing a user\\ that holds the login user's files: %v", err)
	}
	if after := userTreeTestDescriptor(t, outside); after.String() != before.String() {
		t.Fatalf("the file outside the tree got a new owner or access list: %s -> %s", before, after)
	}
	if body, err := os.ReadFile(outside); err != nil || string(body) != "outside" {
		t.Fatalf("the outside file changed: %q %v", body, err)
	}
	if body, err := os.ReadFile(received); err != nil || !bytes.Equal(body, []byte("received through pb send")) {
		t.Fatalf("the received file changed: %q %v", body, err)
	}
	if !windowssecurity.ProtectedDACLMatches(lock, lockDACL) {
		t.Fatal("preparing user\\ rewrote the shared lock directory's DACL")
	}
}

func userTreeTestDescriptor(t *testing.T, path string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor
}

// A user\ poisoned by SYSTEM or an elevated administrator (paperboatd's diagnostics once made user\runtime\ SYSTEM's,
// with a SYSTEM-only folder inside) is given back to the login user by the next install or paperboatd start: the
// sessions catalog refuses a runtime\ the login user does not own, so without this the machine never heals.
func TestPrepareWindowsStateDirsGivesTheLoginUserItsTreeBack(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	scratch := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "base"), filepath.Join(scratch, "run")))
	record := statedir.Install{SID: testSID}
	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(statedir.UserDir(), "runtime")
	diagnostics := filepath.Join(runtimeDir, "daemon", "diagnostics")
	if err := os.MkdirAll(diagnostics, 0o700); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(diagnostics, "note.log")
	if err := os.WriteFile(note, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Written by this elevated process: the elevating administrator's file (owner Administrators), as when an admin
	// approved UAC for the person signed in at the machine, whose SID the record holds.
	written := filepath.Join(runtimeDir, "written-by-the-elevating-admin.json")
	if err := os.WriteFile(written, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{note, diagnostics, runtimeDir} { // the poisoned layout: SYSTEM's, SYSTEM-only
		descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)")
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, _ := descriptor.DACL()
		err = windowssecurity.WithRestorePrivilege(func() error {
			return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, system, nil, dacl, nil)
		})
		if err != nil {
			t.Fatalf("poisoning %s: %v", path, err)
		}
	}

	if err := PrepareWindowsStateDirs(record); err != nil {
		t.Fatalf("preparing a poisoned user\\: %v", err)
	}
	for _, path := range []string{runtimeDir, diagnostics, note, written} {
		descriptor := userTreeTestDescriptor(t, path)
		owner, _, err := descriptor.Owner()
		if err != nil || owner == nil || owner.String() != testSID {
			t.Fatalf("%s owner = %v (%v), want the login user %s", path, owner, err, testSID)
		}
	}
	if !windowssecurity.ProtectedDACLMatches(runtimeDir, windowssecurity.OwnerFullControlDirectoryDACL(testSID)) {
		t.Fatal("runtime\\ did not get the login user's protected DACL")
	}
	if !windowssecurity.ProtectedDACLMatches(note, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;"+testSID+")") {
		t.Fatal("the file inside did not get the login user's protected DACL")
	}
}
