//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Restored from main (foreground_usermode_linux_test.go): an XDG base that is a link (or not the user's own
// directory) is refused before anything is created through it.
func TestForegroundLayoutRefusesALinkedXDGBase(t *testing.T) {
	home, elsewhere := t.TempDir(), t.TempDir()
	link := filepath.Join(home, "state-link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		for _, base := range []string{link, link + "/", file} {
			environment := map[string]string{"HOME": home, key: base}
			err := checkUserStateBases(func(k string) string { return environment[k] })
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("%s at %s: %v", key, base, err)
			}
		}
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("something was created through the link: %v %v", entries, err)
	}
	own := filepath.Join(home, "own")
	if err := os.Mkdir(own, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": own, "XDG_RUNTIME_DIR": filepath.Join(home, "not-yet")}
	if err := checkUserStateBases(func(k string) string { return environment[k] }); err != nil {
		t.Fatalf("the user's own (or a not yet created) XDG directory was refused: %v", err)
	}
}
