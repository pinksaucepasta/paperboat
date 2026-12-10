//go:build linux || darwin

package hostruntimecmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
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

// The function above only protects production if RunDaemon actually runs it in user mode before creating
// state (M7 SEC 8b wiring survivor: deleting the call from RunDaemon left every test green). Run the entry
// point itself with a linked XDG_STATE_HOME: it must refuse with the XDG cause and the exit status for a bad
// environment, before anything is created through the link. Root has no user-mode branch to exercise.
func TestRunDaemonRefusesALinkedXDGBase(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("RunDaemon runs checkUserStateBases only in its user-mode branch")
	}
	home, elsewhere := t.TempDir(), t.TempDir()
	link := filepath.Join(home, "state-link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv(usermode.Env, "") // statedir resolves user mode only once RunDaemon sets it (after the check)
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", link)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "runtime"))
	// Bound the path past the check, should it ever be reached: a usable control URL and no enrollment
	// credential stop the start at checkStart instead of starting children or waiting on the network.
	t.Setenv(ControlURLEnv, "https://example.test")
	t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", "")
	var stderr bytes.Buffer
	code := RunDaemon(context.Background(), PaperboatdOptions{}, &bytes.Buffer{}, &stderr)
	if code != paperboatdExitConfig || !strings.Contains(stderr.String(), "XDG_STATE_HOME") {
		t.Fatalf("RunDaemon with a linked XDG_STATE_HOME: exit=%d stderr=%q, want exit %d naming XDG_STATE_HOME", code, stderr.String(), paperboatdExitConfig)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("something was created through the link: %v %v", entries, err)
	}
}
