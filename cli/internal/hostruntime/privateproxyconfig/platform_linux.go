//go:build linux

package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

func NewPlatformManager(stateRoot string) (*Manager, error) {
	return New(JournalPath(stateRoot), NewLinuxAdapter(ExecRunner{}, os.Getenv))
}

// BrowserProxy reads what this user's desktop proxy setting does now.
func BrowserProxy(ctx context.Context) (Browser, error) {
	return adapterBrowser(ctx, NewLinuxAdapter(ExecRunner{}, os.Getenv), func(raw json.RawMessage) (bool, error) {
		var state linuxState
		err := json.Unmarshal(raw, &state)
		return state.paperboat(BrowserPolicySet), err
	})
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

// paperboat reports that every setting of a state without another proxy is Paperboat's.
func (s linuxState) paperboat(policySet func() bool) bool {
	return (s.Mode == "" || s.Mode == "'auto'") && ((s.KDE == nil || s.KDE.Type == kdePAC) && !s.Policy || policySet())
}

// KeepKDEFile creates kioslaverc, with KDE's own default, for a KDE user who has none: a running Chrome only follows the
// file if it was there when Chrome started.
func KeepKDEFile(home string) error {
	config := filepath.Join(home, ".config")
	if _, err := os.Stat(filepath.Join(config, "kdeglobals")); err != nil {
		return nil
	}
	file, err := os.OpenFile(filepath.Join(config, "kioslaverc"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = file.WriteString("[Proxy Settings]\nProxyType=" + kdeNone + "\n")
	return errors.Join(err, file.Close())
}
