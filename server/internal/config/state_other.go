//go:build !unix

package config

import "os"

// shortcut: no O_NOFOLLOW or owner check off unix; the server runs in a Linux container, upgrade if it ships elsewhere.
func openNoFollow(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 {
		if err == nil {
			err = os.ErrInvalid
		}
		return nil, err
	}
	return os.Open(path)
}

func ownedByUs(os.FileInfo) bool { return true }

func holdState(string) (*os.File, error)                   { return nil, nil }
func aloneWithState(_ *os.File, change func() error) error { return change() }
