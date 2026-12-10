package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// fakeInstall: Base() and user\ in a temporary folder. The login user reads user\; another account is refused
// access to it (statedir.Ensure's DACL), which the stat seam stands in for, so no elevation is needed.
func fakeInstall(t *testing.T, self bool) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "Paperboat")
	if err := os.MkdirAll(filepath.Join(base, "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(base, "run")))
	oldPrivileged, oldStat, oldLogin := privileged, operatorUserDirStat, operatorLoginUser
	t.Cleanup(func() { privileged, operatorUserDirStat, operatorLoginUser = oldPrivileged, oldStat, oldLogin })
	privileged = func() bool { return false }
	operatorLoginUser = func() string { return "alice" }
	if !self {
		operatorUserDirStat = func(path string) (os.FileInfo, error) {
			return nil, &fs.PathError{Op: "GetFileAttributesEx", Path: path, Err: fs.ErrPermission}
		}
	}
	return base
}

// Mutations: access denied taken as the login user (refused account admitted); a missing or replaced user\ passed.
func TestWindowsOperatorGate(t *testing.T) {
	fakeInstall(t, false)
	operatorLoginUser = func() string { return "" } // the service does not answer: the unnamed sentence
	if got := gateRefusal(gate("status")); got != adminclient.OtherAccountMessage("") {
		t.Fatalf("service down: refusal %q", got)
	}
	for name, corrupt := range map[string]func(t *testing.T, base string){
		"user dir missing": func(t *testing.T, base string) {
			if err := os.Remove(filepath.Join(base, "user")); err != nil {
				t.Fatal(err)
			}
		},
		"user dir is a file": func(t *testing.T, base string) {
			if err := os.Remove(filepath.Join(base, "user")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "user"), nil, 0o600); err != nil {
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
