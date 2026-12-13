//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"
)

// L7: the host child's shell is $SHELL (not as root), else the account's shell, else the first usable fallback; each
// must be an absolute clean path to an executable regular file, and links resolve. None usable is refused.
func TestResolveUserShellPriority(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	executable := func(name string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	env, account, fallback := executable("env-shell", 0o755), executable("account-shell", 0o755), executable("fallback-shell", 0o755)
	noexec := executable("noexec", 0o644)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(env, link); err != nil {
		t.Fatal(err)
	}
	lookup, fallbacks := accountShellLookup, fallbackShells
	t.Cleanup(func() { accountShellLookup, fallbackShells = lookup, fallbacks })
	for _, test := range []struct {
		name, shell, account string
		root                 bool
		fallbacks            []string
		want                 string // "" = refused
	}{
		{"$SHELL first", env, account, false, []string{fallback}, env},
		{"$SHELL ignored as root", env, account, true, []string{fallback}, account},
		{"relative $SHELL", "env-shell", account, false, []string{fallback}, account},
		{"$SHELL not executable", noexec, account, false, []string{fallback}, account},
		{"$SHELL link resolved", link, account, false, []string{fallback}, env},
		{"account shell unclean", "", dir + "/../" + filepath.Base(dir) + "/account-shell", false, []string{noexec, fallback}, fallback},
		{"account shell missing", "", filepath.Join(dir, "missing"), false, []string{fallback}, fallback},
		{"nothing usable", "", "", false, []string{noexec, "relative"}, ""},
	} {
		accountShellLookup = func(string) string { return test.account }
		fallbackShells = test.fallbacks
		got, err := resolveUserShell("ana", test.root, func(name string) string {
			if name == "SHELL" {
				return test.shell
			}
			return ""
		})
		if got != test.want || (err == nil) != (test.want != "") {
			t.Errorf("%s: shell %q, err %v; want %q", test.name, got, err, test.want)
		}
	}
}
