//go:build windows

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
)

func sessionsEndpoint() string {
	return `\\.\pipe\PaperboatSessions-` + sessionowner.SessionsGeneration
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
