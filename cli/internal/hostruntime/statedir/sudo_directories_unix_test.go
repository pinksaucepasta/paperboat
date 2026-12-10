//go:build linux || darwin

package statedir

import "testing"

// `sudo -H pb pair` kept the caller's XDG_CONFIG_HOME, so root's sign-in landed in that user's home. A root CLI that
// continues as the login user (BecomeLoginUser) drops every directory variable sudo kept and takes HOME from the
// install record instead; the rest of the environment (PATH, TERM) stays.
func TestSudoDropsTheCallersDirectories(t *testing.T) {
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR", "SUDO_UID", "SUDO_USER", "PAPERBOAT_CONFIG", "PB_RECIPE"} {
		if !rootVariable(name) {
			t.Errorf("%s from the sudo caller is handed to the login user", name)
		}
	}
	// HOME is replaced with the record's (TestBecomeLoginUserDropsRootForGood), not dropped.
	for _, name := range []string{"HOME", "PATH", "TERM", "LANG"} {
		if rootVariable(name) {
			t.Errorf("%s is dropped", name)
		}
	}
}
