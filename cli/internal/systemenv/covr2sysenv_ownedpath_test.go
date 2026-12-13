package systemenv

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The basename predicate itself: the four owned names are owned anywhere, lookalikes are not.
func TestCovR2SysEnvOwnedPathBasenames(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{filepath.Join("etc", "profile.d", "paperboat-env.sh"), true},
		{filepath.Join("etc", "fish", "conf.d", "paperboat-env.fish"), true},
		{filepath.Join("etc", "systemd", "system.conf.d", "paperboat-env.conf"), true},
		{filepath.Join("home", ".config", "paperboat", "env.sh"), true},
		{"paperboat-env.sh", true},
		{filepath.Join("etc", "bashrc"), false},
		{filepath.Join("etc", "paperboat-env.sh.bak"), false},
		{filepath.Join("etc", "mypaperboat-env.sh"), false},
		{filepath.Join("etc", "paperboat-env.fishy"), false},
		{filepath.Join("etc", "PAPERBOAT-ENV.SH"), false},
		{filepath.Join("etc", "env.sh", "nested"), false},
	} {
		if got := ownedPath(tc.path); got != tc.want {
			t.Errorf("ownedPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// Files an earlier layout wrote that the current Files() no longer lists: owned ones are deleted
// whole, shared ones keep every byte except the marked line (and a shared file with no hook is
// untouched). Seeded through a record, since same-layout installs never reach ownedPath.
func TestCovR2SysEnvRemoveStaleRecordFiles(t *testing.T) {
	e := testEnv(t, "linux", nil)
	staleDir := filepath.Join(e.Root, "stale")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(staleDir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Owned bodies carry no marked line: only the whole-file delete can remove them.
	ownedFish := write("paperboat-env.fish", "set -gx OLD 'x'\n")
	ownedSh := write("paperboat-env.sh", "export OLD='x'\n")
	ownedConf := write("paperboat-env.conf", "[Manager]\nDefaultEnvironment=\"OLD=x\"\n")
	ownedEnvSh := write("env.sh", "export OLD='x'\n")
	marked := "[ -r '/nowhere/env.sh' ] && . '/nowhere/env.sh' " + Marker + "\n"
	sharedBashrc := write("bashrc", "# user bashrc\n"+marked+"export MINE=1\n")
	sharedLookalike := write("paperboat-env.sh.bak", "# mine\n"+marked+"still mine\n")
	const plainBody = "# plain user file\nno hook here\n"
	sharedPlain := write("plainrc", plainBody)

	body, err := json.Marshal(Record{
		Schema: RecordSchema,
		Files:  []string{ownedFish, ownedSh, ownedConf, ownedEnvSh, sharedBashrc, sharedLookalike, sharedPlain},
		Values: map[string]string{"API_KEY": "v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.RecordPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.RecordPath(), body, 0o644); err != nil {
		t.Fatal(err)
	}

	m := &fakeManager{}
	removed, err := e.Remove(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{ownedFish, ownedSh, ownedConf, ownedEnvSh} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stale owned file %s survived Remove (%v)", path, err)
		}
		if !contains(removed, path) {
			t.Fatalf("Remove did not report removing %s (removed %v)", path, removed)
		}
	}
	if got := read(t, sharedBashrc); got != "# user bashrc\nexport MINE=1\n" {
		t.Fatalf("shared bashrc = %q, want it kept minus the marked line", got)
	}
	if got := read(t, sharedLookalike); got != "# mine\nstill mine\n" {
		t.Fatalf("lookalike shared file = %q, want it kept minus the marked line", got)
	}
	if got := read(t, sharedPlain); got != plainBody {
		t.Fatalf("plain shared file changed to %q", got)
	}
	if contains(removed, sharedPlain) {
		t.Fatalf("Remove reported removing the untouched plain file: %v", removed)
	}
	if _, err := os.Lstat(e.RecordPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("record survived Remove: %v", err)
	}
	if got := strings.Join(m.unset, ","); got != "API_KEY" {
		t.Fatalf("manager unset %q, want the record's name", got)
	}
}
