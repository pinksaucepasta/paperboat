//go:build linux

package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"os"
)

func NewPlatformManager(stateRoot string) (*Manager, error) {
	return New(JournalPath(stateRoot), NewLinuxAdapter(ExecRunner{}, os.Getenv))
}

// BrowserProxy reads what this user's desktop proxy setting does now.
func BrowserProxy(ctx context.Context) (Browser, error) {
	return adapterBrowser(ctx, NewLinuxAdapter(ExecRunner{}, os.Getenv), func(raw json.RawMessage) (bool, error) {
		var state linuxState
		err := json.Unmarshal(raw, &state)
		return state.Mode == "'auto'", err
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
