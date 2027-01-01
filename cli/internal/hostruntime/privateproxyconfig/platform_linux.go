//go:build linux

package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
)

// NewPlatformManager has no policy: it can only undo (Restore).
func NewPlatformManager(stateRoot string) (*Manager, error) { return NewLinuxManager(stateRoot, nil) }

// NewLinuxManager also gives browsers the PAC through policy where they read no desktop setting.
func NewLinuxManager(stateRoot string, policy Policy) (*Manager, error) {
	if home, err := os.UserHomeDir(); err == nil && policy != nil {
		if err := keepKDEFile(home); err != nil {
			slog.Warn("a browser that is open now follows the exit node only after it is opened again", "error", err)
		}
	}
	return New(JournalPath(stateRoot), NewLinuxAdapter(ExecRunner{}, os.Getenv, policy))
}

// BrowserProxy reads what this user's desktop proxy setting does now.
func BrowserProxy(ctx context.Context) (Browser, error) {
	return adapterBrowser(ctx, NewLinuxAdapter(ExecRunner{}, os.Getenv, nil), func(raw json.RawMessage) (bool, error) {
		var state linuxState
		err := json.Unmarshal(raw, &state)
		return state.paperboat(browserPolicySet), err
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
	return (s.Mode == "" || s.Mode == "'auto'") && (s.KDE == nil || s.KDE.Type == kdePAC) && (s.Policy == nil || policySet())
}

// keepKDEFile creates kioslaverc, with KDE's own default, for a KDE user who has none: a running Chrome only follows the
// file if it was there when Chrome started.
func keepKDEFile(home string) error {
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
