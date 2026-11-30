package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

// stubForegroundLayout gives the test a user state root and a foreground daemon state root holding a registration.
func stubForegroundLayout(t *testing.T, euid int) (sharedRoot string) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("HOME", filepath.Join(base, "home"))
	sharedRoot = filepath.Join(base, "var-lib-paperboat", "runtime")
	if err := os.MkdirAll(sharedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	registration := []byte(`{"inbox_path":"` + filepath.Join(base, "inbox") + `"}`)
	if err := os.WriteFile(filepath.Join(sharedRoot, "machine-registration.json"), registration, 0o600); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldEUID := foregroundRuntimeRoot, runtimeEUID
	foregroundRuntimeRoot, runtimeEUID = func() string { return sharedRoot }, func() int { return euid }
	t.Cleanup(func() { foregroundRuntimeRoot, runtimeEUID = oldRoot, oldEUID })
	return sharedRoot
}

func TestRuntimeStateRootUsesForegroundStateForRootWithoutOwnRegistration(t *testing.T) {
	shared := stubForegroundLayout(t, 0)
	root, foreground, err := runtimeStateRoot()
	if err != nil || root != shared || !foreground {
		t.Fatalf("runtimeStateRoot() = %q, %t, %v; want the foreground daemon's state %q", root, foreground, err, shared)
	}
}

func TestRuntimeStateRootKeepsUserStateForNonRootAndOwnRegistration(t *testing.T) {
	shared := stubForegroundLayout(t, os.Geteuid()+1) // a non-root uid that does not own the foreground state
	root, foreground, err := runtimeStateRoot()
	if err != nil || root == shared || foreground {
		t.Fatalf("non-root runtimeStateRoot() = %q, %t, %v; want its own state root", root, foreground, err)
	}

	runtimeEUID = func() int { return 0 }
	own := root
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "machine-registration.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root, foreground, err = runtimeStateRoot()
	if err != nil || root != own || foreground {
		t.Fatalf("root with its own registration: runtimeStateRoot() = %q, %t, %v; want %q", root, foreground, err, own)
	}

	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", shared+"-explicit")
	if root, foreground, _ = runtimeStateRoot(); root != shared+"-explicit" || foreground {
		t.Fatalf("explicit PAPERBOAT_RUNTIME_STATE_ROOT ignored: %q, %t", root, foreground)
	}
}

func TestRuntimeIdentityStoreReadsForegroundRegistrationAsRoot(t *testing.T) {
	shared := stubForegroundLayout(t, 0)
	store, err := runtimeIdentityStore()
	if err != nil {
		t.Fatal(err)
	}
	// The store opened the foreground root: its machine identity was created there, not in the user root.
	if _, err := os.Stat(filepath.Join(shared, "machine-identity.json")); err != nil || store == nil {
		t.Fatalf("identity store did not open the foreground state root: %v", err)
	}
}

func TestUninstallInboxPathsIncludesForegroundInbox(t *testing.T) {
	shared := stubForegroundLayout(t, 0)
	command := &cobra.Command{}
	command.Flags().String("state-root", "", "")
	paths, err := uninstallInboxPaths(command)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(filepath.Dir(shared)), "inbox")
	found := false
	for _, path := range paths {
		found = found || path == want
	}
	if !found {
		t.Fatalf("uninstallInboxPaths() = %v; want it to preserve the foreground daemon's Inbox %q", paths, want)
	}
}

func TestRuntimeStateRootUsesForegroundStateForItsOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root owner of the foreground state")
	}
	shared := stubForegroundLayout(t, os.Geteuid())
	root, foreground, err := runtimeStateRoot()
	if err != nil || root != shared || !foreground {
		t.Fatalf("owner runtimeStateRoot() = %q, %t, %v; want the foreground state %q", root, foreground, err, shared)
	}
	if got := os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT"); got != shared {
		t.Fatalf("PAPERBOAT_RUNTIME_STATE_ROOT = %q; the owner's detached daemon must inherit %q", got, shared)
	}
}
