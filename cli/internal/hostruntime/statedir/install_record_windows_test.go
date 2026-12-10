//go:build windows

package statedir

import (
	"encoding/json"
	"errors"
	"os/user"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

// install.json is the only record of the account Paperboat serves. A failed read keeps its cause (missing, a native
// sharing violation, a malformed field) without naming the account's SID, and the record reads again once the cause
// is gone.
func TestReadInstallKeepsTheFailureCauseWindows(t *testing.T) {
	windowsLayout(t)
	if _, err := ReadInstall(); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("no record: %v, want ErrNotInstalled", err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	record := Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}
	if err := WriteInstall(record); err != nil {
		t.Fatal(err)
	}
	requireHealthy := func() {
		t.Helper()
		if got, err := ReadInstall(); err != nil || got.SID != record.SID {
			t.Fatalf("the record does not read back: %+v %v", got, err)
		}
	}
	requireHealthy()

	held, err := windows.CreateFile(windows.StringToUTF16Ptr(InstallFile()), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := ReadInstall()
	if err := windows.CloseHandle(held); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(readErr, windows.ERROR_SHARING_VIOLATION) || errors.Is(readErr, ErrNotInstalled) {
		t.Fatalf("a record another process holds: %v, want the sharing violation", readErr)
	}
	if strings.Contains(readErr.Error(), record.SID) {
		t.Fatal("the read error names the account's SID")
	}
	requireHealthy()

	if err := WriteRootFile(InstallFile(), []byte(`{"login_user":"x","uid":"x"}`)); err != nil {
		t.Fatal(err)
	}
	var typed *json.UnmarshalTypeError
	if _, err := ReadInstall(); !errors.As(err, &typed) {
		t.Fatalf("a malformed record: %v, want the decoder's type error", err)
	}
	if err := WriteInstall(record); err != nil {
		t.Fatal(err)
	}
	requireHealthy()
}

// Whoever can write install.json decides which account Paperboat serves: a record another account owns (here this
// test's own account, which an elevated reader does not trust) is refused, and the same file owned by Administrators
// reads again.
func TestInstallRecordOwnedByAnotherAccountIsRefusedWindows(t *testing.T) {
	windowsLayout(t)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	record := Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}
	if err := WriteInstall(record); err != nil {
		t.Fatal(err)
	}
	self, err := windows.StringToSid(account.Uid)
	if err != nil {
		t.Fatal(err)
	}
	if self.IsWellKnown(windows.WinLocalSystemSid) {
		t.Skip("an elevated administrator (not SYSTEM) is needed: SYSTEM is a trusted owner")
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	setOwner := func(owner *windows.SID) {
		t.Helper()
		if err := windowssecurity.WithRestorePrivilege(func() error {
			return windows.SetNamedSecurityInfo(InstallFile(), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	setOwner(self)
	if _, err := ReadInstall(); err == nil || errors.Is(err, ErrNotInstalled) {
		t.Fatalf("a record another account owns: %v, want a refusal", err)
	}
	setOwner(administrators)
	if got, err := ReadInstall(); err != nil || got.SID != record.SID {
		t.Fatalf("the Administrators-owned record: %+v %v", got, err)
	}
}
