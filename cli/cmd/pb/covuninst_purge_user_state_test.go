package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/spf13/cobra"
)

type covUninstCredSeams struct {
	purgeCalls  int
	lockedCalls int
}

// covUninstInstallCredSeams replaces the credential store calls of purgeUserPaperboatState.
func covUninstInstallCredSeams(t *testing.T, purgeErr error, locked bool) *covUninstCredSeams {
	t.Helper()
	seams := &covUninstCredSeams{}
	origPurge, origLocked := purgeCredentialStore, credentialStoreLocked
	purgeCredentialStore = func() error {
		seams.purgeCalls++
		return purgeErr
	}
	credentialStoreLocked = func() bool {
		seams.lockedCalls++
		return locked
	}
	t.Cleanup(func() {
		purgeCredentialStore = origPurge
		credentialStoreLocked = origLocked
	})
	return seams
}

// covUninstIsolatePurgeHome points every path purgeUserPaperboatState resolves at a temporary home.
func covUninstIsolatePurgeHome(t *testing.T) string {
	t.Helper()
	t.Cleanup(xdg.Reload) // first, so it runs last: after t.Setenv put the process's own HOME and XDG_* back
	home := isolatedReplacementNote(t)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir reads USERPROFILE
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, ".run"))
	t.Setenv("PAPERBOAT_CONFIG", "")
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	xdg.Reload()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(home, "pb-base"), filepath.Join(home, "pb-run")))
	return home
}

func covUninstWriteStateFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func covUninstAssertPurgeFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v, want its contents kept", path, err)
	}
	if string(got) != want {
		t.Fatalf("%s contents = %q, want %q (byte-identical)", path, got, want)
	}
}

func covUninstAssertPurgeAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: Lstat err = %v, want absent", path, err)
	}
}

// covUninstPlantPurgeState plants, under a --state-root named paperboat: an owned config file, a foreign
// file Paperboat did not create, and a preserved Inbox inside a directory Paperboat otherwise owns
// whole (credentials/secrets), so keeping it proves the preserved list is honoured.
func covUninstPlantPurgeState(t *testing.T) (command *cobra.Command, stderr *bytes.Buffer, owned, foreign, inboxDir, inboxFile string) {
	t.Helper()
	home := covUninstIsolatePurgeHome(t)
	root := filepath.Join(home, "state-root", "paperboat")
	owned = filepath.Join(root, "config.json")
	foreign = filepath.Join(root, "operator.password")
	inboxDir = filepath.Join(root, "credentials", "secrets")
	inboxFile = filepath.Join(inboxDir, "received.secret")
	covUninstWriteStateFile(t, owned, "owned")
	covUninstWriteStateFile(t, foreign, "foreign-kept")
	covUninstWriteStateFile(t, inboxFile, "inbox-kept")
	stderr = &bytes.Buffer{}
	command = &cobra.Command{}
	command.Flags().String("config", "", "")
	command.Flags().String("state-root", root, "")
	command.SetErr(stderr)
	command.SetOut(&bytes.Buffer{})
	return command, stderr, owned, foreign, inboxDir, inboxFile
}

// Owned state goes, the foreign file and the preserved Inbox stay byte-identical, the credential store
// is purged once, and with an unlocked store nothing is printed.
func TestCovUninstPurgeUserPaperboatStateRemovesOwnedKeepsForeignAndInbox(t *testing.T) {
	seams := covUninstInstallCredSeams(t, nil, false)
	command, stderr, owned, foreign, inboxDir, inboxFile := covUninstPlantPurgeState(t)
	if err := purgeUserPaperboatState(command, []string{inboxDir}); err != nil {
		t.Fatalf("purgeUserPaperboatState: %v, want nil", err)
	}
	if seams.purgeCalls != 1 || seams.lockedCalls != 1 {
		t.Fatalf("credential seams: purge calls %d, locked calls %d, want 1 and 1", seams.purgeCalls, seams.lockedCalls)
	}
	covUninstAssertPurgeAbsent(t, owned)
	covUninstAssertPurgeFile(t, foreign, "foreign-kept")
	covUninstAssertPurgeFile(t, inboxFile, "inbox-kept")
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want nothing printed for an unlocked credential store", stderr.String())
	}
}

// A credential-store failure is joined into the result, never swallowed, and never stops the path removal.
func TestCovUninstPurgeUserPaperboatStateJoinsCredentialErrorAndStillRemoves(t *testing.T) {
	failure := errors.New("covUninst credential store unavailable")
	seams := covUninstInstallCredSeams(t, failure, false)
	command, stderr, owned, foreign, inboxDir, inboxFile := covUninstPlantPurgeState(t)
	err := purgeUserPaperboatState(command, []string{inboxDir})
	if !errors.Is(err, failure) {
		t.Fatalf("purgeUserPaperboatState error = %v, want the credential failure %v", err, failure)
	}
	if seams.purgeCalls != 1 {
		t.Fatalf("credential purge ran %d times, want 1", seams.purgeCalls)
	}
	covUninstAssertPurgeAbsent(t, owned)
	covUninstAssertPurgeFile(t, foreign, "foreign-kept")
	covUninstAssertPurgeFile(t, inboxFile, "inbox-kept")
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want nothing printed for an unlocked credential store", stderr.String())
	}
}

// A locked keyring is reported as left in place, and that alone does not fail the purge.
func TestCovUninstPurgeUserPaperboatStateLockedKeyringWarnsAndDoesNotFail(t *testing.T) {
	seams := covUninstInstallCredSeams(t, nil, true)
	command, stderr, owned, foreign, inboxDir, inboxFile := covUninstPlantPurgeState(t)
	if err := purgeUserPaperboatState(command, []string{inboxDir}); err != nil {
		t.Fatalf("purgeUserPaperboatState with a locked keyring: %v, want nil", err)
	}
	if seams.purgeCalls != 1 {
		t.Fatalf("credential purge ran %d times, want 1", seams.purgeCalls)
	}
	for _, want := range []string{
		"The desktop keyring is locked in this session",
		"was left there",
		"run pb reset again from the unlocked desktop session",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), want)
		}
	}
	covUninstAssertPurgeAbsent(t, owned)
	covUninstAssertPurgeFile(t, foreign, "foreign-kept")
	covUninstAssertPurgeFile(t, inboxFile, "inbox-kept")
}

// An unsafe --state-root (a file, not a directory) is reported, the credential purge still ran, and the
// named file is not removed.
func TestCovUninstPurgeUserPaperboatStateReportsUnsafeStateRoot(t *testing.T) {
	seams := covUninstInstallCredSeams(t, nil, false)
	home := covUninstIsolatePurgeHome(t)
	notADir := filepath.Join(home, "state-root-file")
	covUninstWriteStateFile(t, notADir, "not-a-dir")
	stderr := &bytes.Buffer{}
	command := &cobra.Command{}
	command.Flags().String("config", "", "")
	command.Flags().String("state-root", notADir, "")
	command.SetErr(stderr)
	command.SetOut(&bytes.Buffer{})
	err := purgeUserPaperboatState(command, nil)
	if err == nil || !strings.Contains(err.Error(), "--state-root is not a directory") {
		t.Fatalf("purgeUserPaperboatState error = %v, want the unsafe --state-root refusal", err)
	}
	if seams.purgeCalls != 1 {
		t.Fatalf("credential purge ran %d times, want 1 despite the unsafe path", seams.purgeCalls)
	}
	covUninstAssertPurgeFile(t, notADir, "not-a-dir")
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want nothing printed for an unlocked credential store", stderr.String())
	}
}
