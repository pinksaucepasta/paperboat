package statedir

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// windowsLayout points statedir at a fresh directory laid out for the current account (needs elevation:
// root\ is SYSTEM + Administrators only). The deleted statedir.Ensure made these directories with these DACLs;
// production now makes them in hostinstall.PrepareWindowsStateDirs, which this package cannot import, so the
// test builds the same layout with its own DACL helper.
func windowsLayout(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process")
	}
	windowstest.OwnNewObjectsAsAdministrators(t)
	dir := t.TempDir()
	t.Cleanup(setBaseForTest(filepath.Join(dir, "state"), filepath.Join(dir, "run")))
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		path, dacl string
	}{
		{Base(), "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;" + account.Uid + ")"},
		{RootDir(), rootDACL},
		{UserDir(), windowssecurity.OwnerFullControlDirectoryDACL(account.Uid)},
	} {
		if err := os.Mkdir(step.path, 0o700); err != nil {
			t.Fatal(err)
		}
		setDACL(t, step.path, step.dacl)
	}
}

func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

// WriteInstall works on Windows (no POSIX owner) and its file passes the trusted read.
func TestInstallRecordRoundTripWindows(t *testing.T) {
	windowsLayout(t)
	account, _ := user.Current()
	if err := WriteInstall(Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}); err != nil {
		t.Fatalf("WriteInstall: %v", err)
	}
	record, err := ReadInstall()
	if err != nil || record.SID != account.Uid {
		t.Fatalf("ReadInstall = %+v, %v", record, err)
	}
	if err := WriteRootFile(filepath.Join(UpdateDir(), "pending.json"), []byte("{}")); err != nil {
		t.Fatalf("WriteRootFile: %v", err)
	}
	if err := CheckAdminOnly(RootDir()); err != nil {
		t.Fatalf("root\\ is not admin-only: %v", err)
	}
}

// A root file that another account may write, a NULL DACL, a link, or a user-writable directory is refused.
func TestReadRootFileRefusesUntrustedWindows(t *testing.T) {
	windowsLayout(t)
	path := filepath.Join(RootDir(), "x.json")
	write := func() {
		t.Helper()
		if err := WriteRootFile(path, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRootFile(path, 1<<10); err != nil {
			t.Fatalf("a fresh root file is refused: %v", err)
		}
	}
	write()
	setDACL(t, path, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;BU)")
	if _, err := ReadRootFile(path, 1<<10); err == nil {
		t.Error("a root file writable by Users was read")
	}
	_ = os.Remove(path)
	write()
	setDACL(t, path, "D:NO_ACCESS_CONTROL")
	if _, err := ReadRootFile(path, 1<<10); err == nil {
		t.Error("a root file with a NULL DACL was read")
	}
	_ = os.Remove(path)
	write()
	link := filepath.Join(RootDir(), "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRootFile(link, 1<<10); err == nil {
		t.Error("a link was followed")
	}
	setDACL(t, RootDir(), "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;FA;;;BU)")
	if _, err := ReadRootFile(path, 1<<10); err == nil {
		t.Error("a file in a Users-writable root\\ was read")
	}
}

// An elevated process keeps the ProgramData root whatever PAPERBOAT_USER_MODE and XDG_STATE_HOME say (a user can set
// both in HKCU\Environment, which a UAC rerun inherits).
func TestElevatedBaseIgnoresUserModeVariables(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process")
	}
	t.Setenv(localtestroot.EnvName, "") // the real layout, not the test root
	t.Setenv("PAPERBOAT_USER_MODE", "1")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if got, want := Base(), platformBase(); got != want {
		t.Fatalf("Base() = %q, want %q", got, want)
	}
	if usermode.Enabled() {
		t.Fatal("user mode is on in an elevated process")
	}
}

// AB9: the root-file check refuses an object or callback allow entry that grants write (its SID is not read), and
// accepts one that only grants read (rootupdate's checkAdminDescriptor).
func TestAdminOnlyRefusesObjectAndCallbackWriters(t *testing.T) {
	const base = "O:SYD:P(A;;FA;;;SY)(A;;FA;;;BA)"
	for sddl, refused := range map[string]bool{
		base: false,
		base + "(OA;;FW;bf967aba-0de6-11d0-a285-00aa003049e2;;WD)": true,
		base + "(XA;;FW;;;WD;(Member_of {SID(BA)}))":               true,
		base + "(OA;;FR;bf967aba-0de6-11d0-a285-00aa003049e2;;WD)": false,
		base + "(A;;FW;;;WD)": true,
	} {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatalf("%s: %v", sddl, err)
		}
		if err := adminOnly(descriptor, "file"); (err != nil) != refused {
			t.Fatalf("%s: adminOnly = %v, want refused %v", sddl, err, refused)
		}
	}
}

// D9: each account has its own work pipe, never the admin or daemon pipe's name.
func TestWorkPipeIsPerAccount(t *testing.T) {
	a, b := WorkPipe("S-1-5-21-1-2-3-1001"), WorkPipe("S-1-5-21-1-2-3-1002")
	if a == b || a != `\\.\pipe\paperboat-S-1-5-21-1-2-3-1001` || a == AdminPipe() {
		t.Fatalf("work pipes %q and %q", a, b)
	}
}

// The login user's runtime\ (and config\, logs\) are its own and carry the protected owner-only DACL: the session
// catalog refused an inherited copy of user\'s DACL, or an owner other than the login user, so no sessions owner
// published on a fresh Windows install (2026-12-14).
func TestUserDirEnsureProtectsTheUserFolders(t *testing.T) {
	windowsLayout(t)
	if err := UserDirEnsure(); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	want := windowssecurity.OwnerFullControlDirectoryDACL(user.User.Sid.String())
	for _, name := range []string{"config", "runtime", "logs"} {
		if ok, err := windowssecurity.CheckProtectedDACLMatches(filepath.Join(UserDir(), name), want); err != nil || !ok {
			t.Fatalf("%s DACL is not the protected owner DACL (%v)", name, err)
		}
		// This elevated test token creates objects owned by Administrators, as the S4U host child of an admin does.
		if !windowssecurity.OwnerMatchesSID(filepath.Join(UserDir(), name), user.User.Sid) {
			t.Fatalf("%s is not owned by the login user", name)
		}
	}
}
