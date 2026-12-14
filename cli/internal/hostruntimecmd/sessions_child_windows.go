//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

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

// stopSessionsProcess ends one owner of this account. An owner that already exited is stopped: while any handle
// holds its object open, TerminateProcess on it fails with access denied, so its exit code decides.
func stopSessionsProcess(_ context.Context, pid int) error {
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(handle)
	err = windows.TerminateProcess(handle, 1)
	var code uint32
	if err != nil && windows.GetExitCodeProcess(handle, &code) == nil && code != 259 { // 259: STILL_ACTIVE
		return nil
	}
	return err
}
