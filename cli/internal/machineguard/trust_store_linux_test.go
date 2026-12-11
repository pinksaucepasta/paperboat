//go:build linux

package machineguard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// useTrustStore points the guard's Linux trust store at a temporary directory and counts update-ca-certificates runs.
func useTrustStore(t *testing.T) (directory string, updates *int) {
	t.Helper()
	directory, updates = t.TempDir(), new(int)
	previousDirectory, previousRun := linuxSystemTrustDirectory, runLinuxTrust
	linuxSystemTrustDirectory = directory
	runLinuxTrust = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		if name == "update-ca-certificates" {
			*updates++
		}
		return nil, nil
	}
	t.Cleanup(func() { linuxSystemTrustDirectory, runLinuxTrust = previousDirectory, previousRun })
	return directory, updates
}

func writeTrustFile(t *testing.T, directory string, root ownedRoot) string {
	t.Helper()
	path := linuxOwnedTrustPath(directory, root.suffix)
	if err := os.WriteFile(path, root.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func requirePresent(t *testing.T, want bool, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); (err == nil) != want {
			t.Fatalf("%s present=%v, want %v", path, err == nil, want)
		}
	}
}

// removeLocalTrust (a browser domain's root retired by applyBrowserDomainTrust) removes that root's trust file and
// nothing else: other roots' trust stays, the root's own state stays (the caller owns it), one trust update runs.
func TestRemoveLocalTrustRemovesOnlyThatRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("owned trust files must be root's")
	}
	directory, updates := useTrustStore(t)
	state := t.TempDir()
	retired, kept := createOwnedRootFixture(t, state, "retired.example.test"), createOwnedRootFixture(t, state, "active.example.test")
	retiredFile, keptFile := writeTrustFile(t, directory, retired), writeTrustFile(t, directory, kept)
	if err := removeLocalTrust(t.Context(), Config{}, retired.pem); err != nil {
		t.Fatal(err)
	}
	requirePresent(t, false, retiredFile)
	requirePresent(t, true, keptFile, filepath.Join(retired.directory, "rootCA.pem"))
	if *updates != 1 {
		t.Fatalf("trust updates = %d, want 1", *updates)
	}
}

// Trust material at the guard's path that is not root's, and a cancelled call, are left exactly as they are.
func TestRemoveLocalTrustRefusesBeforeChangingTrust(t *testing.T) {
	directory, updates := useTrustStore(t)
	owned := createOwnedRootFixture(t, t.TempDir(), "active.example.test")
	path := writeTrustFile(t, directory, owned)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := removeLocalTrust(ctx, Config{}, owned.pem); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled removal = %v", err)
	}
	if os.Geteuid() != 0 {
		if err := removeLocalTrust(t.Context(), Config{}, owned.pem); err == nil {
			t.Fatal("removed a trust file another account owns")
		}
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, owned.pem) || *updates != 0 {
		t.Fatalf("trust changed: read %v, updates %d", err, *updates)
	}
}

// cleanupHistoricalTrustExcept (after a CA renewal) removes every recorded root that is neither active nor an approved
// browser domain, trust file and state, with one trust update, and keeps the active root.
func TestCleanupHistoricalTrustExceptRemovesRetiredRoots(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the guard's certificate state must be root's")
	}
	directory, updates := useTrustStore(t)
	state := testStateDir(t)
	active, retired := createOwnedRootFixture(t, state, "active.example.test"), createOwnedRootFixture(t, state, "retired.example.test")
	activeFile, retiredFile := writeTrustFile(t, directory, active), writeTrustFile(t, directory, retired)
	if err := cleanupHistoricalTrustExcept(t.Context(), Config{StateDir: state}, active.pem); err != nil {
		t.Fatal(err)
	}
	requirePresent(t, false, retiredFile, retired.directory)
	requirePresent(t, true, activeFile, filepath.Join(active.directory, "rootCA.pem"))
	if *updates != 1 {
		t.Fatalf("trust updates = %d, want 1", *updates)
	}
	// Nothing retired left: no trust update.
	if err := cleanupHistoricalTrustExcept(t.Context(), Config{StateDir: state}, active.pem); err != nil || *updates != 1 {
		t.Fatalf("second cleanup err=%v updates=%d", err, *updates)
	}
}

// An unreadable active root stops the cleanup before any trust changes.
func TestCleanupHistoricalTrustExceptRefusesAnInvalidActiveRoot(t *testing.T) {
	_, updates := useTrustStore(t)
	if err := cleanupHistoricalTrustExcept(t.Context(), Config{StateDir: t.TempDir()}, []byte("not a certificate")); err == nil || *updates != 0 {
		t.Fatalf("err=%v updates=%d", err, *updates)
	}
}
