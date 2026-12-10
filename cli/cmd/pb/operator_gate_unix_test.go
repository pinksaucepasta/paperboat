//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// fakeInstall: Base() 0755 and user/ 0700, both owned by this test's account (root's when run as root; user mode
// makes a normal user's own Base() trusted). The caller is that account (self) or the next uid; never privileged.
func fakeInstall(t *testing.T, self bool) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "paperboat")
	if err := os.MkdirAll(filepath.Join(base, "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(base, "run")))
	t.Setenv(usermode.Env, "1")
	euid := os.Geteuid()
	if !self {
		euid++
	}
	oldPrivileged, oldEUID, oldName := privileged, operatorEUID, operatorName
	t.Cleanup(func() { privileged, operatorEUID, operatorName = oldPrivileged, oldEUID, oldName })
	privileged = func() bool { return false }
	operatorEUID = func() int { return euid }
	operatorName = func(int) string { return "alice" }
	return base
}

// Mutations each case catches: user/ missing passed as no install; os.Stat instead of os.Lstat (symlink); no IsDir
// check (file); no owner/mode check on Base() (group-writable, symlinked Base()).
func TestOperatorGateFailsClosed(t *testing.T) {
	for name, corrupt := range map[string]func(t *testing.T, base string){
		"user dir missing": func(t *testing.T, base string) { removePath(t, filepath.Join(base, "user")) },
		"user dir is a symlink": func(t *testing.T, base string) {
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			removePath(t, filepath.Join(base, "user"))
			if err := os.Symlink(target, filepath.Join(base, "user")); err != nil {
				t.Fatal(err)
			}
		},
		"user dir is a file": func(t *testing.T, base string) {
			removePath(t, filepath.Join(base, "user"))
			if err := os.WriteFile(filepath.Join(base, "user"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"base writable by others": func(t *testing.T, base string) {
			if err := os.Chmod(base, 0o775); err != nil {
				t.Fatal(err)
			}
		},
		"base is a symlink": func(t *testing.T, base string) {
			moved := filepath.Join(t.TempDir(), "real")
			if err := os.Rename(base, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, base); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			corrupt(t, fakeInstall(t, true))
			assertFailsClosed(t, name)
		})
	}
}

func removePath(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorGateNamesTheLoginUserByUID(t *testing.T) {
	fakeInstall(t, false)
	var asked int
	operatorName = func(uid int) string { asked = uid; return "alice" }
	_ = gate("status")
	if asked != os.Geteuid() {
		t.Fatalf("named uid %d, want user/'s owner %d", asked, os.Geteuid())
	}
}
