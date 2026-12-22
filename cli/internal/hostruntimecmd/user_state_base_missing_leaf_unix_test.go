//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Review R1: a base that does not exist yet is created by os.MkdirAll through whatever its existing ancestors are,
// so a link (or a directory anyone can write) above a missing leaf is refused too; a missing leaf below the user's
// own directory still passes.
func TestUserStateBaseBehindALinkWithAMissingLeafIsRefused(t *testing.T) {
	home, elsewhere := t.TempDir(), t.TempDir()
	link := filepath.Join(home, "link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(home, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		for _, base := range []string{filepath.Join(link, "sub"), filepath.Join(link, "sub", "deeper"), filepath.Join(open, "sub")} {
			environment := map[string]string{key: base}
			if err := checkUserStateBases(func(k string) string { return environment[k] }); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("%s at %s: %v", key, base, err)
			}
		}
	}
	environment := map[string]string{"XDG_STATE_HOME": filepath.Join(home, "state", "missing"), "XDG_RUNTIME_DIR": filepath.Join(home, "run")}
	if err := checkUserStateBases(func(k string) string { return environment[k] }); err != nil {
		t.Fatalf("a missing leaf below the user's own directory was refused: %v", err)
	}
}

// Without XDG_STATE_HOME the state is in ~/.local/state: another account's ~/.local is refused, also behind a link.
func TestHomeStateOfAnotherAccountIsRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can give a directory to another account")
	}
	home := t.TempDir()
	local := filepath.Join(home, ".local")
	check := func() error {
		return checkUserStateBases(func(k string) string { return map[string]string{"HOME": home}[k] })
	}
	if err := check(); err != nil {
		t.Fatalf("no ~/.local yet: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(local, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := check(); err != nil {
		t.Fatalf("own ~/.local: %v", err)
	}
	if err := os.Chown(local, 4711, 4711); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), local+" belongs to another account") {
		t.Fatalf("another account's ~/.local: %v", err)
	}
	if err := os.Rename(local, filepath.Join(home, "theirs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("theirs", local); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), "belongs to another account") {
		t.Fatalf("a link to another account's directory: %v", err)
	}
}
