//go:build windows

package hostinstall

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// terminateInstalledProcesses ends what runs from the installed pb.exe; removeOwnedTree removes the
// tree and leaves a file still in use to the next restart.

// TestHelperStaysRunningUntilStdinCloses is the program the tests below start from a copy of this test binary: a
// running pb.exe whose image Windows will not delete.
func TestHelperStaysRunningUntilStdinCloses(t *testing.T) {
	if os.Getenv("PB_TEST_STAY_RUNNING") != "1" {
		t.Skip("runs only as the running image of the uninstall tests")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// startRunningImage runs a copy of this test binary as image until stop (or the test's end).
func startRunningImage(t *testing.T, image string) (exited <-chan struct{}, stop func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, body, 0o700); err != nil {
		t.Fatal(err)
	}
	running := exec.Command(image, "-test.run=^TestHelperStaysRunningUntilStdinCloses$")
	running.Env = append(os.Environ(), "PB_TEST_STAY_RUNNING=1")
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = running.Wait(); close(done) }()
	stop = func() {
		_ = stdin.Close()
		<-done
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = running.Process.Kill()
		<-done
	})
	if err := os.Remove(image); err == nil {
		t.Fatal("fixture: Windows deleted the image of a running program")
	}
	return done, stop
}

func waitImageExited(t *testing.T, exited <-chan struct{}) {
	t.Helper()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the process running from the install is still running")
	}
}

// recordRestartDeletions replaces the boot-time deletion with a record of what would be deleted.
func recordRestartDeletions(t *testing.T) *[]string {
	t.Helper()
	var registered []string
	restore := deleteWindowsFileAtRestart
	deleteWindowsFileAtRestart = func(path *uint16) error {
		registered = append(registered, windows.UTF16PtrToString(path))
		return nil
	}
	t.Cleanup(func() { deleteWindowsFileAtRestart = restore })
	return &registered
}

// longPathTempDir is t.TempDir without 8.3 short names: process image names are compared as full long paths.
func longPathTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func requireElevatedForOwnedTree(t *testing.T) {
	t.Helper()
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required: removeOwnedTree removes only an Administrators-owned tree")
	}
}

// An old `pb login` still running from the install is ended before the root is removed, so the
// removal does not fail with "Access is denied".
func TestUninstallEndsARunningImageBeforeRemovingItsRoot(t *testing.T) {
	requireElevatedForOwnedTree(t)
	root := filepath.Join(longPathTempDir(t), "Paperboat")
	makeAdministratorsOwnedTreeRoot(t, root)
	image := filepath.Join(root, "bin", "pb.exe")
	exited, _ := startRunningImage(t, image)
	registered := recordRestartDeletions(t)

	if err := terminateInstalledProcesses(image); err != nil {
		t.Fatalf("end the processes that run from the install: %v", err)
	}
	waitImageExited(t, exited)
	if atRestart, err := removeOwnedTreeAtRestart(root); err != nil || atRestart {
		t.Fatalf("remove the install after its processes ended: atRestart=%v err=%v, want false and nil", atRestart, err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the install root is still there: %v", err)
	}
	if len(*registered) != 0 {
		t.Fatalf("left to the restart although nothing was in use: %v", *registered)
	}
}

// A running image nobody can free before its holder exits is moved aside, so its name is free for a reinstall before
// the restart, and registered for deletion at the restart: the file first, then the directories from the inside out
// (Windows deletes a directory only when empty). What is not in use goes now; a later run removes the rest.
func TestInstalledImageStillInUseIsDeletedAtRestart(t *testing.T) {
	requireElevatedForOwnedTree(t)
	root := filepath.Join(longPathTempDir(t), "Paperboat")
	makeAdministratorsOwnedTreeRoot(t, root)
	image := filepath.Join(root, "bin", "pb.exe")
	_, stop := startRunningImage(t, image)
	for _, path := range []string{filepath.Join(root, "bin", "note.txt"), filepath.Join(root, "state", "x.json")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	registered := recordRestartDeletions(t)

	// Reported, so Uninstall returns ErrRemovalAtRestart and pb uninstall tells the user a restart finishes it.
	if atRestart, err := removeOwnedTreeAtRestart(root); err != nil || !atRestart {
		t.Fatalf("a tree with a running image: atRestart=%v err=%v; want what is in use left to the restart", atRestart, err)
	}
	if _, err := os.Lstat(image); !os.IsNotExist(err) {
		t.Fatalf("the running image kept its name: a reinstall's pb.exe would be deleted at the restart: %v", err)
	}
	// Windows renames a folder holding a running image aside too, so the aside image may sit under bin\ or
	// under the renamed-aside directories; the restart registrations must name the aside locations that are
	// actually on disk, the file first, then the directories from the inside out.
	var retired []string
	if err := filepath.WalkDir(filepath.Dir(root), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasPrefix(entry.Name(), "pb.exe.delete-") {
			retired = append(retired, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(retired) != 1 {
		t.Fatalf("images moved aside = %v, want one", retired)
	}
	want := []string{retired[0], filepath.Dir(retired[0]), filepath.Dir(filepath.Dir(retired[0]))}
	if fmt.Sprint(*registered) != fmt.Sprint(want) {
		t.Fatalf("registered for deletion at restart:\n got %v\nwant %v", *registered, want)
	}
	for _, path := range []string{filepath.Join(root, "bin", "note.txt"), filepath.Join(root, "state")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s was not in use and stayed: %v", path, err)
		}
	}

	stop()
	if err := removeOwnedTree(root); err != nil {
		t.Fatalf("after the process ended: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the install root is still there: %v", err)
	}
	if len(*registered) != len(want) {
		t.Fatalf("a free tree was left to the restart: %v", (*registered)[len(want):])
	}
}

// A process ID from a snapshot can be reused before it is opened. Only a process whose image, read
// through the handle that ends it, is the installed pb.exe is ended.
func TestInstalledProcessWithAnotherImageIsNotEnded(t *testing.T) {
	base := longPathTempDir(t)
	image := filepath.Join(base, "running", "pb.exe")
	exited, _ := startRunningImage(t, image)

	if err := terminateInstalledProcesses(filepath.Join(base, "listed", "pb.exe")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		t.Fatal("a pb.exe that is not the installed one was ended")
	case <-time.After(500 * time.Millisecond):
	}
	if err := terminateInstalledProcesses(image); err != nil {
		t.Fatal(err)
	}
	waitImageExited(t, exited)
}

// pb install and an update move a running pb.exe aside; the sessions process started from it keeps running from the
// new name and must still be ended by an uninstall.
func TestUninstallEndsAPBThatWasMovedAside(t *testing.T) {
	bin := filepath.Join(longPathTempDir(t), "bin")
	for _, aside := range []string{".pb.exe.pb-install-previous", "pb.old-2026.12.28.1.exe"} {
		image := filepath.Join(bin, "pb.exe")
		exited, _ := startRunningImage(t, image)
		if err := os.Rename(image, filepath.Join(bin, aside)); err != nil {
			t.Fatal(err)
		}
		if err := terminateInstalledProcesses(image); err != nil {
			t.Fatal(err)
		}
		waitImageExited(t, exited)
	}
}

// A process the sweep is not allowed to end is reported with its ID and what to do, never passed over.
func TestUninstallNamesAProcessItCannotEnd(t *testing.T) {
	image := filepath.Join(longPathTempDir(t), "bin", "pb.exe")
	exited, _ := startRunningImage(t, image)
	denyAccess(t, image, "D:P(D;;0x0001;;;WD)(A;;0x101000;;;WD)")
	err := terminateInstalledProcesses(image)
	if err == nil || !strings.Contains(err.Error(), "restart this computer") || !strings.Contains(err.Error(), "pb.exe process ") {
		t.Fatalf("terminateInstalledProcesses = %v, want the process named and what to do", err)
	}
	select {
	case <-exited:
		t.Fatal("fixture: the process was ended although ending it is denied")
	default:
	}
}

// onlyDebugOpens is the DACL of a process nobody may query or end, as another account's is to an administrator.
const onlyDebugOpens = "D:P(D;;0x1401;;;WD)(A;;0x100000;;;WD)"

// A process the sweep cannot even query is not called Paperboat's and does not fail the uninstall.
func TestUninstallLeavesAProcessItCannotCheck(t *testing.T) {
	image := filepath.Join(longPathTempDir(t), "bin", "pb.exe")
	exited, _ := startRunningImage(t, image)
	denyAccess(t, image, onlyDebugOpens)
	if err := terminateInstalledProcesses(image); err != nil {
		t.Fatalf("terminateInstalledProcesses = %v, want nil for a process that may be another program's", err)
	}
	select {
	case <-exited:
		t.Fatal("fixture: the process was ended although it cannot be opened")
	default:
	}
}

// An elevated administrator ends the install's process of another signed-in account: SeDebugPrivilege opens it.
func TestUninstallEndsAProcessOnlyDebugPrivilegeOpens(t *testing.T) {
	requireElevatedForOwnedTree(t)
	image := filepath.Join(longPathTempDir(t), "bin", "pb.exe")
	exited, _ := startRunningImage(t, image)
	denyAccess(t, image, onlyDebugOpens)
	if err := terminateInstalledProcesses(image); err != nil {
		t.Fatal(err)
	}
	waitImageExited(t, exited)
}

// denyAccess gives the process running image the DACL sddl.
func denyAccess(t *testing.T, image, sddl string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	denied := 0
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		query, openErr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.WRITE_DAC, false, entry.ProcessID)
		if openErr != nil {
			continue
		}
		buffer := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buffer))
		if windows.QueryFullProcessImageName(query, 0, &buffer[0], &size) == nil && strings.EqualFold(windows.UTF16ToString(buffer[:size]), image) {
			if err := windows.SetSecurityInfo(query, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
				t.Fatal(err)
			}
			denied++
		}
		_ = windows.CloseHandle(query)
	}
	if denied != 1 {
		t.Fatalf("fixture: %d processes run %s, want 1", denied, image)
	}
}

// pb uninstall runs from the installed pb.exe: it renames its folder aside and the helper removes that folder once pb ended. Only
// a folder still in use then is left to the restart; other names stay.
func TestHelperRemovesTheFolderTheRunningProgramSetAside(t *testing.T) {
	requireElevatedForOwnedTree(t)
	parent := longPathTempDir(t)
	root := filepath.Join(parent, "Paperboat")
	makeAdministratorsOwnedTreeRoot(t, root)
	_, stop := startRunningImage(t, filepath.Join(root, "bin", "pb.exe"))
	other := filepath.Join(parent, "Paperboat.delete-mine")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	registered := recordRestartDeletions(t)

	if inUse, err := removeOwnedTreeInUse(root); err != nil || len(inUse) == 0 || len(*registered) != 0 {
		t.Fatalf("first pass: in use %v, registered %v, err %v", inUse, *registered, err)
	}
	if atRestart, err := removeSetAsideIn(parent, 1); err != nil || !atRestart || len(*registered) == 0 {
		t.Fatalf("still running: atRestart=%v registered %v err=%v", atRestart, *registered, err)
	}
	*registered = nil
	stop()
	if atRestart, err := removeSetAsideIn(parent, asideAttempts); err != nil || atRestart || len(*registered) != 0 {
		t.Fatalf("after it ended: atRestart=%v registered %v err=%v", atRestart, *registered, err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(other) {
		t.Fatalf("left %v (%v), want only %s", entries, err, other)
	}
}
