//go:build darwin

package privateproxyconfig

import (
	"context"
	"errors"
	"os"
)

// The system auto-proxy needs administrator rights and is one setting
// for every user, so the root machine guard owns it (machineguard preview_pac_darwin.go) and hostd never runs
// networksetup.

// NewPlatformManager would change every user's setting, which only the guard may do.
func NewPlatformManager(string) (*Manager, error) {
	return nil, errors.New("the machine guard owns the macOS proxy setting")
}

// BrowserProxy reads what the proxy settings of the network in use do now.
func BrowserProxy(ctx context.Context) (Browser, error) {
	out, err := ExecRunner{}.Run(ctx, "/usr/sbin/scutil", "--proxy")
	if err != nil {
		return "", err
	}
	return scutilBrowser(string(out)), nil
}

func validateProxyJournal(_ *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("private proxy journal must be a regular 0600 file")
	}
	return nil
}

func syncProxyDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
