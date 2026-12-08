//go:build linux || darwin

package hostinstall

import (
	"os/user"
	"path/filepath"
	"testing"
)

// protectedScratchParent returns the root user's home directory for tests that
// publish a protected session-owner catalog. Catalog custody requires every
// ancestor to be root-owned, but $HOME can still name the invoking user's home
// when tests run under `sudo -E`, so $HOME is not used here.
func protectedScratchParent(t *testing.T) string {
	t.Helper()
	u, err := user.LookupId("0")
	if err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(u.HomeDir)
	if err != nil {
		t.Fatal(err)
	}
	return home
}
