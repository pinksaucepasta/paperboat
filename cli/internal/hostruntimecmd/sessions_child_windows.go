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

func sessionsEndpoint(generation string) string {
	return `\\.\pipe\PaperboatSessionOwner-` + sessionowner.SessionsInstance + "-" + generation
}

func prepareSessionsEndpoint(d sessionowner.Descriptor) error {
	return sessionowner.PrepareNativeEndpoint(d)
}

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

// stopSessionsProcess ends one owner of this account.
func stopSessionsProcess(_ context.Context, pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	return process.Kill()
}

// currentWindowsSID is this process's user SID (P3 keeps it in worker_windows.go, which does not build on the
// integration yet: see host_child_hostd_windows.go).
func currentWindowsSID() (string, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return "", errors.Join(errors.New("the login user's Windows SID is unavailable"), err)
	}
	return user.User.Sid.String(), nil
}
