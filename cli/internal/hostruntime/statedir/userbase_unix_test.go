//go:build linux || darwin

package statedir

import (
	"path/filepath"
	"testing"
)

// User mode keeps its state in the persistent state home, never in a runtime (tmpfs) directory.
func TestUserBaseIsTheStateHome(t *testing.T) {
	home := filepath.Join(string(filepath.Separator)+"home", "u")
	state := filepath.Join(string(filepath.Separator)+"var", "lib", "paperboat")
	for _, test := range []struct{ xdg, want string }{
		{state, filepath.Join(state, "paperboat")},
		{"", filepath.Join(home, ".local", "state", "paperboat")},
		{"relative", filepath.Join(home, ".local", "state", "paperboat")},
	} {
		env := map[string]string{"HOME": home, "XDG_STATE_HOME": test.xdg, "XDG_RUNTIME_DIR": "/run/user/1000"}
		if got := userBase(func(key string) string { return env[key] }); got != test.want {
			t.Fatalf("XDG_STATE_HOME=%q: base = %q, want %q", test.xdg, got, test.want)
		}
	}
}
