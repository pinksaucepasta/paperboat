//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"os/user"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
)

func sessionsEndpoint() string {
	return filepath.Join(sessionowner.SessionsCatalogRoot(), "control.sock")
}

func prepareSessionsEndpoint(d sessionowner.Descriptor) error {
	if err := os.MkdirAll(filepath.Dir(d.Endpoint), 0o700); err != nil {
		return err
	}
	// A socket left by a sessions child that ended is replaced; a live one is refused by the owner's own lock.
	return d.Validate()
}

func currentSessionsAccount() (sessionsAccount, error) {
	account, err := user.Current()
	if err != nil {
		return sessionsAccount{}, err
	}
	home := account.HomeDir
	if home == "" || !filepath.IsAbs(home) {
		home = "/"
	}
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		shell = "/bin/sh"
	}
	if resolved, err := filepath.EvalSymlinks(shell); err == nil {
		shell = resolved
	}
	return sessionsAccount{uid: os.Geteuid(), gid: os.Getegid(), home: filepath.Clean(home), shell: shell}, nil
}
