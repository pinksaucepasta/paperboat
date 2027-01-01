package userpaths

import (
	"errors"
	"path/filepath"
	"testing"
)

// A file uninstall would leave behind cannot be given a place in the account's folders.
func TestOnlyNamesUninstallKnowsAreHandedOut(t *testing.T) {
	for _, place := range []func(string) (string, error){Config, Cache} {
		if path, err := place("machineguard/trusted-ca"); err != nil || !filepath.IsAbs(path) {
			t.Fatalf("path=%q error=%v", path, err)
		}
		for _, name := range []string{"forgotten.json", "forgotten/menu.json", "../menu.json", "menu.json/../x", "", "."} {
			if path, err := place(name); !errors.Is(err, ErrInvalid) {
				t.Errorf("%q was handed out as %q: %v", name, path, err)
			}
		}
	}
}
