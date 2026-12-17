//go:build linux || darwin

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// golden 2026.12.17.1, every box cell (G-03, CELL-pair-box, CELL-team-box, ...): a container without systemd has
// only the pb that pb install copied to /usr/local/bin (installBinaryOnly), and pb daemon --foreground recorded the
// install. Root's pb uninstall ran the login user's home cleanup with /usr/lib/paperboat/pb, which such a machine
// never has: it failed "... is missing", kept /usr/local/bin/pb and the empty Inbox. That copy is the installation:
// uninstall runs the cleanup with it and removes it, and leaves the shared command folder.
func TestUninstallOfABinaryOnlyInstallRunsAndRemovesTheCommandCopy(t *testing.T) {
	account, err := lookupLoginAccount(statedir.Install{LoginUser: mustCurrentUser(t), UID: os.Getuid(), GID: os.Getgid()})
	if err != nil {
		t.Skip("the test account is not in the account database:", err)
	}
	t.Setenv(usermode.Env, "") // declared off: a non-root test process could otherwise be inferred user mode
	h, _ := testHost(t, "linux")
	h.managedUnit = false
	h.stopSessions = stopSessionsAsLoginUser(h.binary) // as defaultUnixHost wires them
	h.cleanHome = cleanHomeAsLoginUser(h.binary, func(string) {})
	commandDir := filepath.Join(t.TempDir(), "usr-local-bin")
	if err := os.MkdirAll(commandDir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.link = filepath.Join(commandDir, "pb")
	seen := filepath.Join(t.TempDir(), "seen")
	if err := os.WriteFile(h.link, []byte("#!/bin/sh\necho \"$*\" >> "+seen+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(statedir.Install{LoginUser: account.name, UID: int(account.uid), GID: int(account.gid), Home: account.home, ControlURL: "https://pprbt.example", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statedir.InstallFile(), record, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("uninstall of a binary-only install: %v", err)
	}
	ran, _ := os.ReadFile(seen)
	if !strings.Contains(string(ran), "daemon __userdir home-cleanup") {
		t.Fatalf("the home cleanup did not run with the command copy; it ran %q", ran)
	}
	for _, path := range []string{h.link, statedir.Base(), statedir.RunDir()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived the uninstall: %v", path, err)
		}
	}
	if _, err := os.Stat(commandDir); err != nil {
		t.Fatalf("the shared command folder went with pb: %v", err)
	}
}

// A pb-named file at the command path is pb's only when the install record or the running uninstall proves it; a
// link (the service layout) and a user-mode account never take this path.
func TestBinaryOnlyLayoutNeedsProofTheCommandIsPb(t *testing.T) {
	t.Setenv(usermode.Env, "")
	h, _ := testHost(t, "linux")
	h.managedUnit = false
	h.link = filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(h.link, []byte("someone else's pb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := h.binaryOnlyLayout(); got.binary == h.link {
		t.Fatal("without an install record a pb this process does not run was taken for the installation")
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	record := `{"login_user":"root","uid":0,"gid":0,"home":"/root","control_url":"https://pprbt.example","version":"test"}`
	if err := os.WriteFile(statedir.InstallFile(), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := h.binaryOnlyLayout(); got.binary != h.link {
		t.Fatalf("with the install record the command copy is the installation; binary %q", got.binary)
	}
	if os.Geteuid() != 0 { // user mode is off for root
		t.Setenv(usermode.Env, "1")
		if got := h.binaryOnlyLayout(); got.binary == h.link {
			t.Fatal("a user-mode uninstall took the system command copy")
		}
	}
	t.Setenv(usermode.Env, "")
	if err := os.Remove(h.link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.binary, h.link); err != nil {
		t.Fatal(err)
	}
	if got := h.binaryOnlyLayout(); got.binary == h.link {
		t.Fatal("a link at the command path (the service layout) was taken for a binary-only install")
	}
}
