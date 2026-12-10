//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// fakeInstall: a system Base() 0755 and user/ 0700, both owned by this test's account, which stands in for root
// (operatorBaseOwner). The caller is that account (self) or the next uid; never privileged.
func fakeInstall(t *testing.T, self bool) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "paperboat")
	if err := os.MkdirAll(filepath.Join(base, "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	euid := os.Geteuid()
	if !self {
		euid++
	}
	oldPrivileged, oldBase, oldOwner, oldEUID, oldName := privileged, operatorSystemBase, operatorBaseOwner, operatorEUID, operatorName
	t.Cleanup(func() {
		privileged, operatorSystemBase, operatorBaseOwner, operatorEUID, operatorName = oldPrivileged, oldBase, oldOwner, oldEUID, oldName
	})
	privileged = func() bool { return false }
	operatorSystemBase = func() string { return base }
	operatorBaseOwner = uint32(os.Geteuid())
	operatorEUID = func() int { return euid }
	operatorName = func(int) string { return "alice" }
	return base
}

// PAPERBOAT_USER_MODE=1 moves statedir.Base() to the caller's own state home, never the system install the gate
// checks. Mutations: the gate reading statedir.Base(); `pb daemon` (which sets user mode for its children) exempt.
func TestOperatorGateUserModeStillChecksTheSystemInstall(t *testing.T) {
	if reflect.ValueOf(operatorSystemBase).Pointer() != reflect.ValueOf(statedir.SystemBase).Pointer() {
		t.Fatal("the gate does not read statedir.SystemBase") // statedir's TestSystemBaseIgnoresUserMode covers the rest
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // an empty user-mode state home
	t.Setenv(usermode.Env, "1")
	fakeInstall(t, false)
	want := adminclient.OtherAccountMessage("alice")
	for _, args := range [][]string{{"status"}, {"login"}, {"daemon"}, {"daemon", "--foreground"}, {"daemon", "start"}} {
		if got := gateRefusal(gate(args...)); got != want {
			t.Fatalf("user mode %v over a system install: refusal %q", args, got)
		}
	}
	if err := gate("daemon", "__host"); err != nil {
		t.Fatalf("hidden entry point refused: %v", err)
	}
}

// Without a system install user mode is the account's own Paperboat (a container run with --user).
func TestOperatorGateUserModeWithoutSystemInstall(t *testing.T) {
	t.Setenv(usermode.Env, "1")
	fakeInstall(t, false)
	missing := filepath.Join(t.TempDir(), "missing")
	operatorSystemBase = func() string { return missing }
	for _, args := range [][]string{{"status"}, {"daemon", "--foreground"}, {"daemon", "start"}} {
		if err := gate(args...); err != nil {
			t.Fatalf("user mode %v without a system install: %v", args, err)
		}
	}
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
