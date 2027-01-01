//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
)

// UserUmask does nothing on Windows: there is no umask; a child's files take their folder's inherited ACL.
func UserUmask() {}

// prepareSessionsEndpoint: the named pipe is created when the sessions owner starts; there is no directory to prepare.
func prepareSessionsEndpoint(d sessionowner.Descriptor) error { return d.Validate() }

func currentSessionsAccount() (sessionsAccount, error) {
	sid, err := currentWindowsSID()
	if err != nil {
		return sessionsAccount{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return sessionsAccount{}, errors.Join(errors.New("the login user's profile directory is unavailable"), err)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return sessionsAccount{}, err
	}
	return sessionsAccount{uid: 0, gid: 0, sid: sid, home: filepath.Clean(home), shell: filepath.Join(system, "cmd.exe")}, nil
}

// stopUnlistedSessions is stopSessionsOf for the calling account.
func stopUnlistedSessions(ctx context.Context, executable string) error {
	sid, err := currentWindowsSID()
	if err != nil {
		return err
	}
	return stopSessionsOf(ctx, executable, sid)
}

// stopSessionsOf ends sid's `daemon __sessions` processes of the install at executable, also one whose pb.exe an
// update or install moved aside. Each is ended while its query handle is open, so the ID is not reused.
func stopSessionsOf(ctx context.Context, executable, sid string) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return fmt.Errorf("listing processes to end the terminals: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	var errs []error
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		handle, openErr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if openErr != nil {
			continue // another account's or the system's
		}
		if isSessionsProcess(handle, executable, sid) {
			errs = append(errs, stopSessionsProcess(ctx, int(entry.ProcessID)))
		}
		_ = windows.CloseHandle(handle)
	}
	return errors.Join(errs...)
}

// isSessionsProcess: process runs the install's pb.exe as sid with exactly the arguments `daemon __sessions`.
func isSessionsProcess(process windows.Handle, executable, sid string) bool {
	image := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(image))
	if windows.QueryFullProcessImageName(process, 0, &image[0], &size) != nil ||
		!hostinstall.IsInstalledImage(windows.UTF16ToString(image[:size]), executable) {
		return false
	}
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	if user, err := token.GetTokenUser(); err != nil || user.User.Sid.String() != sid {
		return false
	}
	buffer := make([]byte, 64<<10)
	var length uint32
	if windows.NtQueryInformationProcess(process, windows.ProcessCommandLineInformation, unsafe.Pointer(&buffer[0]), uint32(len(buffer)), &length) != nil {
		return false
	}
	arguments, err := windows.DecomposeCommandLine((*windows.NTUnicodeString)(unsafe.Pointer(&buffer[0])).String())
	return err == nil && len(arguments) == 3 && arguments[1] == "daemon" && arguments[2] == "__sessions"
}

// stopSessionsProcess ends one owner of this account and waits for it. An owner that already exited is stopped: while
// any handle holds its object open, TerminateProcess on it fails with access denied, so its exit code decides.
func stopSessionsProcess(_ context.Context, pid int) error {
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil // no such process
	}
	if err != nil {
		return fmt.Errorf("ending the terminals process %d failed: %w", pid, err)
	}
	defer windows.CloseHandle(handle)
	if err := windows.TerminateProcess(handle, 1); err != nil {
		var code uint32
		if windows.GetExitCodeProcess(handle, &code) == nil && code != 259 { // 259: STILL_ACTIVE
			return nil
		}
		return fmt.Errorf("ending the terminals process %d failed: %w", pid, err)
	}
	if event, err := windows.WaitForSingleObject(handle, 10_000); event != windows.WAIT_OBJECT_0 {
		return errors.Join(fmt.Errorf("the terminals process %d did not end within 10 seconds", pid), err)
	}
	return nil
}
