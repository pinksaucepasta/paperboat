//go:build windows

package hostinstall

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

const testSID = "S-1-5-21-1111111111-2222222222-3333333333-1001"

func TestPaperboatServiceCommandLineIsAlwaysQuoted(t *testing.T) {
	for _, executable := range []string{`C:\Program Files\Paperboat\bin\pb.exe`, `C:\pb\pb.exe`} {
		got := windowsServiceCommandLine(executable)
		if got != `"`+executable+`" daemon` {
			t.Fatalf("command line = %q", got)
		}
	}
}

func TestPaperboatServiceConfig(t *testing.T) {
	config := windowsServiceConfig(`C:\Program Files\Paperboat\bin\pb.exe`)
	if config.ServiceStartName != "LocalSystem" || config.StartType != mgr.StartAutomatic || config.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS ||
		config.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED || config.DelayedAutoStart || config.ErrorControl != mgr.ErrorNormal {
		t.Fatalf("config = %+v", config)
	}
	if config.BinaryPathName != `"C:\Program Files\Paperboat\bin\pb.exe" daemon` {
		t.Fatalf("binary path = %q", config.BinaryPathName)
	}
	if WindowsServiceName != "Paperboat" {
		t.Fatalf("service name = %q", WindowsServiceName)
	}
}

// Every failure restarts paperboatd, the first within a second, backing off to about a minute (SCM repeats the last).
func TestPaperboatServiceRecoveryRestartsEveryTime(t *testing.T) {
	actions := windowsServiceRecovery()
	if len(actions) != 9 || actions[0].Delay != time.Second || actions[len(actions)-1].Delay != 64*time.Second {
		t.Fatalf("actions = %v", actions)
	}
	for i, action := range actions {
		if action.Type != mgr.ServiceRestart || i > 0 && action.Delay <= actions[i-1].Delay {
			t.Fatalf("action %d = %+v", i, action)
		}
	}
}

func TestPaperboatServiceDACL(t *testing.T) {
	descriptor, err := windows.SecurityDescriptorFromString(windowsServiceSDDL)
	if err != nil {
		t.Fatalf("DACL does not parse: %v", err)
	}
	checkPaperboatServiceDACL(t, descriptor)
}

// checkPaperboatServiceDACL checks the effective rights per account in a service's DACL (not the SDDL text): SYSTEM and
// Administrators full; interactive users query + start only (pb doctor --repair, pb service start); other local users
// query only. Nobody else may stop, change or delete it.
func checkPaperboatServiceDACL(t *testing.T, descriptor *windows.SECURITY_DESCRIPTOR) {
	t.Helper()
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	rights := map[string]uint32{}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("ACE %d is not an allow ACE", i)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		rights[sid.String()] |= uint32(ace.Mask)
	}
	const (
		query   = windows.SERVICE_QUERY_CONFIG | windows.SERVICE_QUERY_STATUS | windows.SERVICE_INTERROGATE
		control = windows.SERVICE_STOP | windows.SERVICE_PAUSE_CONTINUE | windows.SERVICE_CHANGE_CONFIG | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER
	)
	for sid, want := range map[string]uint32{"S-1-5-18": windows.SERVICE_ALL_ACCESS, "S-1-5-32-544": windows.SERVICE_ALL_ACCESS} {
		if rights[sid]&want != want {
			t.Fatalf("%s lacks full control: %#x", sid, rights[sid])
		}
	}
	interactive, users := rights["S-1-5-4"], rights["S-1-5-32-545"]
	if interactive&(query|windows.SERVICE_START) != query|windows.SERVICE_START || interactive&control != 0 {
		t.Fatalf("interactive users: %#x", interactive)
	}
	if users&query != query || users&(control|windows.SERVICE_START) != 0 {
		t.Fatalf("local users: %#x", users)
	}
	if len(rights) != 4 {
		t.Fatalf("unexpected accounts in the service DACL: %v", rights)
	}
}

func TestRemoveOwnedTreeDeletesAJunctionNotItsTarget(t *testing.T) {
	base := t.TempDir()
	outside, root := base+`\outside`, base+`\root`
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	makeAdministratorsOwnedTreeRoot(t, root)
	if err := os.MkdirAll(root+`\a\b`, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{outside + `\keep.txt`, root + `\a\b\x.txt`, root + `\y.txt`} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", root+`\a\link`, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, output)
	}
	if err := removeOwnedTree(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root still exists: %v", err)
	}
	if _, err := os.Stat(outside + `\keep.txt`); err != nil {
		t.Fatalf("the junction's target was deleted: %v", err)
	}
	if err := removeOwnedTree(root); err != nil {
		t.Fatalf("removing a missing tree: %v", err)
	}
}

func TestStateDirectoryDACLs(t *testing.T) {
	if got := windowsRootDACL(); got != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" {
		t.Fatalf("root DACL = %q", got)
	}
	user := windowsUserDACL(testSID)
	if user != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;"+testSID+")" {
		t.Fatalf("user DACL = %q", user)
	}
	base := windowsBaseDACL(testSID)
	if strings.Contains(base, "OICI;FA;;;"+testSID) || !strings.Contains(base, testSID) {
		t.Fatalf("base DACL must let the login user traverse, not own: %q", base)
	}
	if !strings.HasPrefix(base, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)") { // W2-3: ssh\ inherits them
		t.Fatalf("base DACL must pass SYSTEM and Administrators on to what is made in it: %q", base)
	}
	for _, sddl := range []string{windowsRootDACL(), user, base} {
		if _, err := windows.SecurityDescriptorFromString(sddl); err != nil {
			t.Fatalf("%q does not parse: %v", sddl, err)
		}
	}
}

func TestInstallRecordNamesTheElevatingUser(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	record := installRecord(InstallRequest{User: `DESKTOP\ana`, UserSID: testSID, Home: `C:\Users\ana`, ControlURL: "https://control.example"}, now)
	if record.LoginUser != `DESKTOP\ana` || record.SID != testSID || record.UID != -1 || record.GID != -1 || record.Home != `C:\Users\ana` || record.ControlURL != "https://control.example" || !record.Installed.Equal(now) {
		t.Fatalf("record = %+v", record)
	}
	if record.NoMenuBar || !installRecord(InstallRequest{NoMenuBar: true}, now).NoMenuBar {
		t.Fatal("the record does not carry the menu bar choice")
	}
}

func TestInstallRequestValidation(t *testing.T) {
	good := InstallRequest{User: "ana", UserSID: testSID, Home: `C:\Users\ana`, ControlURL: "https://control.example", SourceLength: 10, SourceSHA256: strings.Repeat("ab", 32), MachineName: "build-box"}
	if err := validateInstallRequest(good); err != nil {
		t.Fatalf("good request refused: %v", err)
	}
	loopback := good
	loopback.ControlURL = "http://127.0.0.1:8080"
	if err := validateInstallRequest(loopback); err != nil {
		t.Fatalf("loopback http refused: %v", err)
	}
	for name, mutate := range map[string]func(*InstallRequest){
		"bad sid":       func(r *InstallRequest) { r.UserSID = "S-1-bogus" },
		"no user":       func(r *InstallRequest) { r.User = "" },
		"newline user":  func(r *InstallRequest) { r.User = "ana\nroot" },
		"relative home": func(r *InstallRequest) { r.Home = `Users\ana` },
		"bad url":       func(r *InstallRequest) { r.ControlURL = "file:///c:/x" },
		// L3: the Unix installer's control URL rule (ValidControlURL).
		"plain http remote":     func(r *InstallRequest) { r.ControlURL = "http://control.example" },
		"userinfo in url":       func(r *InstallRequest) { r.ControlURL = "https://u:p@control.example" },
		"query in url":          func(r *InstallRequest) { r.ControlURL = "https://control.example/?a=1" },
		"no control url":        func(r *InstallRequest) { r.ControlURL = "" },
		"not a url":             func(r *InstallRequest) { r.ControlURL = "not a url" },
		"hostless url":          func(r *InstallRequest) { r.ControlURL = "https://" },
		"system":                func(r *InstallRequest) { r.UserSID = "S-1-5-18" },
		"local service":         func(r *InstallRequest) { r.UserSID = "S-1-5-19" },
		"admins group":          func(r *InstallRequest) { r.UserSID = "S-1-5-32-544" },
		"digest without length": func(r *InstallRequest) { r.SourceLength = 0 },
		// D14: the digest is required and well formed, as on Unix.
		"no digest":             func(r *InstallRequest) { r.SourceSHA256, r.SourceLength = "", 0 },
		"length without digest": func(r *InstallRequest) { r.SourceSHA256 = "" },
		"short digest":          func(r *InstallRequest) { r.SourceSHA256 = strings.Repeat("a", 63) },
		"non-hex digest":        func(r *InstallRequest) { r.SourceSHA256 = strings.Repeat("zz", 32) },
		"upper-case digest":     func(r *InstallRequest) { r.SourceSHA256 = strings.Repeat("AB", 32) },
		"flag as machine name":  func(r *InstallRequest) { r.MachineName = "--state-root" },
		"machine name with dot": func(r *InstallRequest) { r.MachineName = "box.example" },
	} {
		request := good
		mutate(&request)
		if err := validateInstallRequest(request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func dirInfoRecord(name string, attributes uint32, last bool) []byte {
	encoded := windows.StringToUTF16(name)
	encoded = encoded[:len(encoded)-1]
	size := dirInfoName + 2*len(encoded)
	size = (size + 7) &^ 7
	record := make([]byte, size)
	if !last {
		binary.LittleEndian.PutUint32(record[dirInfoNextOffset:], uint32(size))
	}
	binary.LittleEndian.PutUint32(record[dirInfoAttributes:], attributes)
	binary.LittleEndian.PutUint32(record[dirInfoNameLength:], uint32(2*len(encoded)))
	for i, unit := range encoded {
		binary.LittleEndian.PutUint16(record[dirInfoName+2*i:], unit)
	}
	return record
}

func TestParseWindowsDirInfo(t *testing.T) {
	buffer := append(append(append(dirInfoRecord(".", windows.FILE_ATTRIBUTE_DIRECTORY, false), dirInfoRecord("config", windows.FILE_ATTRIBUTE_DIRECTORY, false)...), dirInfoRecord("link", windows.FILE_ATTRIBUTE_REPARSE_POINT, false)...), dirInfoRecord("é.json", 0, true)...)
	entries, err := parseWindowsDirInfo(buffer)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[0].name != "config" || entries[1].attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || entries[2].name != "é.json" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestParseWindowsDirInfoRefusesBadOffsets(t *testing.T) {
	record := dirInfoRecord("x", 0, false)
	binary.LittleEndian.PutUint32(record[dirInfoNextOffset:], 4) // points inside its own header
	if _, err := parseWindowsDirInfo(append(record, make([]byte, 200)...)); err == nil {
		t.Fatal("a next offset inside the record must be refused")
	}
	short := dirInfoRecord("name", 0, true)
	binary.LittleEndian.PutUint32(short[dirInfoNameLength:], 4096)
	if _, err := parseWindowsDirInfo(short); err == nil {
		t.Fatal("a name length past the buffer must be refused")
	}
}

func TestOpenWindowsChildRefusesPathNames(t *testing.T) {
	for _, name := range []string{"", `..\x`, "a/b", "a\x00"} {
		if _, err := openWindowsChild(0, name, windowsRemoveAccess); err == nil {
			t.Fatalf("name %q accepted", name)
		}
	}
}

func TestWindowsEnrollmentRoundTrip(t *testing.T) {
	restore := statedir.SetBaseForTest(t.TempDir(), t.TempDir())
	defer restore()
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadWindowsEnrollment(); err != nil || data != nil {
		t.Fatalf("no enrollment: %q %v", data, err)
	}
	if err := writeWindowsEnrollment(windowsEnrollment{Credential: "pbe_token", MachineID: "m-1", Name: "build-box", OwnerAccountID: "user_1", OwnerEmail: "ana@example.test"}); err != nil {
		t.Fatal(err)
	}
	data, err := ReadWindowsEnrollment()
	if err != nil || !strings.Contains(string(data), `"enrollment_credential":"pbe_token"`) || !strings.Contains(string(data), `"machine_id":"m-1"`) ||
		!strings.Contains(string(data), `"name":"build-box"`) {
		t.Fatalf("enrollment = %q, %v", data, err)
	}
	// win-diff-1 W3: the first paperboatd start used to delete it, so an enrollment that failed once was gone for good.
	if again, err := ReadWindowsEnrollment(); err != nil || string(again) != string(data) {
		t.Fatalf("the enrollment is gone before a host child confirmed it: %q %v", again, err)
	}
	if err := RemoveWindowsEnrollment(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(WindowsEnrollmentFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a confirmed enrollment stays on disk")
	}
	if err := RemoveWindowsEnrollment(); err != nil {
		t.Fatalf("removing no enrollment: %v", err)
	}
	if err := os.WriteFile(WindowsEnrollmentFile(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWindowsEnrollment(); err == nil {
		t.Fatal("an unusable enrollment was accepted")
	}
	if _, err := os.Lstat(WindowsEnrollmentFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an unusable enrollment stays to be offered again")
	}
}

func TestInstallRequestRefusesBadEnrollment(t *testing.T) {
	request := InstallRequest{User: "ana", UserSID: testSID, ControlURL: "https://control.example", EnrollmentCredential: "pbe token",
		SourceLength: 10, SourceSHA256: strings.Repeat("ab", 32)}
	if err := validateInstallRequest(request); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	request.EnrollmentCredential = strings.Repeat("x", maxWindowsEnrollment+1)
	if err := validateInstallRequest(request); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	// A pairing names the account the administrator confirmed; paperboatd checks it before the token is used.
	request.EnrollmentCredential = "pbe_token"
	if err := validateInstallRequest(request); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("pairing without a confirmed account: err = %v", err)
	}
}

// The updater replaces pb.exe only in a folder SYSTEM or Administrators own: a folder the installer creates ends up
// owned by one of them (or this test's own unelevated account), and a folder another account made is refused.
func TestEnsureWindowsDirectoryOwner(t *testing.T) {
	dir := t.TempDir() + `\bin`
	if err := ensureWindowsDirectoryDACL(dir, statedir.WindowsBinaryDACL); err != nil {
		t.Fatal(err)
	}
	handle, err := openWindowsDirectoryNoFollow(dir, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if err := requireTrustedOwner(handle, dir); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsDirectoryDACL(dir, statedir.WindowsBinaryDACL); err != nil {
		t.Fatalf("second prepare of an owned folder: %v", err)
	}
}

// P-17: a second, standard account must be able to start pb.exe, or Windows answers "Access is denied" before pb can
// say who set it up. The installed file (and so every file the updater stages beside it) grants Users read and run,
// and no write; nor does its folder.
func TestInstalledBinaryAdmitsEveryLocalUserToReadAndRun(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	dir := t.TempDir() + `\bin`
	if err := ensureWindowsDirectoryDACL(dir, statedir.WindowsBinaryDACL); err != nil {
		t.Fatal(err)
	}
	source := t.TempDir() + `\source.exe`
	if err := os.WriteFile(source, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := dir + `\pb.exe`
	staged, err := stageWindowsBinary(pinTestFile(t, source), target)
	if err != nil {
		t.Fatal(err)
	}
	if err := commitWindowsBinary(staged, target); err != nil {
		t.Fatal(err)
	}
	windowstest.RequireUsersReadRunNoWrite(t, target)
	// W2-9: Users read and run, but neither pb.exe nor its folder is writable by anyone but SYSTEM or Administrators.
	for _, path := range []string{target, dir} {
		if err := statedir.CheckAdminOnly(path); err != nil {
			t.Fatalf("a non-administrator could change %s: %v", path, err)
		}
	}
}

// pinTestFile pins a file that is not the running image, as pinExecutable does after its identity check.
func pinTestFile(t *testing.T, path string) pinnedExecutable {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	pinned := pinnedExecutable{path: path, file: file}
	t.Cleanup(pinned.close)
	if pinned.length, pinned.sha256, err = pinned.copyTo(io.Discard); err != nil {
		t.Fatal(err)
	}
	return pinned
}

// The staged copy must hash to the pinned digest: a mismatch stages nothing and never touches target.
func TestStageWindowsBinaryRefusesBytesThatAreNotThePinnedDigest(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "source.exe"), filepath.Join(dir, "bin", "pb.exe")
	if err := os.WriteFile(source, []byte("MZ verified"), 0o755); err != nil {
		t.Fatal(err)
	}
	pinned := pinTestFile(t, source)
	pinned.sha256 = strings.Repeat("0", 64)
	if staged, err := stageWindowsBinary(pinned, target); err == nil {
		t.Fatalf("bytes that are not the pinned digest were staged at %s", staged)
	}
	for _, path := range []string{target, target + ".new"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was written: %v", path, err)
		}
	}
}

// Nothing is opened by path after the pin: a junction in the pinned path repointed to another folder afterwards does
// not change what is staged.
func TestStageWindowsBinaryCopiesThePinnedFileNotThePath(t *testing.T) {
	dir := t.TempDir()
	verified, other, link := filepath.Join(dir, "verified"), filepath.Join(dir, "other"), filepath.Join(dir, "link")
	for folder, content := range map[string]string{verified: "MZ verified", other: "MZ swapped!"} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "pb.exe"), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	junction := func(target string) {
		t.Helper()
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, output)
		}
	}
	junction(verified)
	pinned := pinTestFile(t, filepath.Join(link, "pb.exe"))
	if err := os.Remove(link); err != nil { // removes the junction itself, not its target
		t.Fatal(err)
	}
	junction(other)
	target := filepath.Join(dir, "bin", "pb.exe")
	staged, err := stageWindowsBinary(pinned, target)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(staged); err != nil || string(got) != "MZ verified" {
		t.Fatalf("staged %q (%v), want the pinned file's bytes", got, err)
	}
}

// The installed pb.exe pinned through another spelling of its path (a junction here; 8.3 names and \\?\ alike) is
// recognised by file ID: nothing is staged, so the running service's binary is never replaced by itself.
func TestStageWindowsBinarySkipsTheInstalledFileUnderAnotherName(t *testing.T) {
	dir := t.TempDir()
	bin, link := filepath.Join(dir, "bin"), filepath.Join(dir, "link")
	target := filepath.Join(bin, "pb.exe")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("MZ installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, bin).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, output)
	}
	staged, err := stageWindowsBinary(pinTestFile(t, filepath.Join(link, "pb.exe")), target)
	if err != nil || staged != "" {
		t.Fatalf("the installed file under another name was staged: %q %v", staged, err)
	}
	if _, err := os.Stat(target + ".new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a staged copy was written: %v", err)
	}
}

// InstallService installs only the pinned image it runs from, and refuses before touching the service when that
// image is not the one the caller verified (pb install / pb login pass their digest).
func TestInstallServiceRefusesAnImageThatIsNotTheVerifiedOne(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	request := InstallRequest{User: "ana", UserSID: testSID, ControlURL: "https://control.example",
		SourceLength: 1, SourceSHA256: strings.Repeat("0", 64)}
	err := InstallService(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "changed after pb verified it") {
		t.Fatalf("InstallService with another digest = %v", err)
	}
}

// Every kind of PaperboatSshd setup failure names what the user can do, and none falls through to no advice.
func TestWindowsSSHDAdviceNamesTheRemedyForEachKind(t *testing.T) {
	for cause, want := range map[error]string{
		&os.PathError{Op: "open", Path: "sshd.exe", Err: windows.ERROR_SHARING_VIOLATION}: "close the program",
		windowsopenssh.ErrServiceOwnership:                                                "pb doctor --repair",
		windowsopenssh.ErrUntrustedBinary:                                                 "remove that installation",
		windowsopenssh.ErrInstallerUnavailable:                                            "allows the download",
		context.DeadlineExceeded:                                                          "allows the download",
		errors.New("anything else"):                                                       "pb doctor --repair",
	} {
		advice := windowsSSHDAdvice(fmt.Errorf("wrapped: %w", cause))
		if !strings.Contains(advice, want) || !strings.HasSuffix(advice, "then run the command again") {
			t.Errorf("advice for %v = %q; want %q and the retry", cause, advice, want)
		}
	}
}

// pb update on a disabled service is refused with the exact command that lets it restart; manual and automatic start
// restart through the service manager's recovery and are not refused.
func TestWindowsRestartRefusalNamesTheFix(t *testing.T) {
	err := windowsRestartRefusal(mgr.StartDisabled)
	if err == nil || !strings.Contains(err.Error(), "Set-Service Paperboat -StartupType Manual") || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled service: %v", err)
	}
	for _, startType := range []uint32{0, mgr.StartManual, mgr.StartAutomatic} {
		if err := windowsRestartRefusal(startType); err != nil {
			t.Fatalf("start type %d refused: %v", startType, err)
		}
	}
}
