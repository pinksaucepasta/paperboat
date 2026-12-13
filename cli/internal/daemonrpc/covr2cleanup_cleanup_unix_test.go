//go:build !windows

package daemonrpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

const covR2CleanupSentinel = "covR2Cleanup preserve"

func covR2CleanupSkipRootOverride(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 && localtestroot.Root() == "" {
		t.Skip("root ignores the override")
	}
}

// covR2CleanupCanonical points PAPERBOAT_RUNTIME_STATE_ROOT at a short
// private root and returns it with the canonical daemon socket below it.
// canonicalSocketAddress resolves to <root>/run/daemon.sock, and the run
// directory is pre-created 0700 so a sentinel lock can be planted before
// the first resolution creates the layout.
func covR2CleanupCanonical(t *testing.T) (string, string) {
	t.Helper()
	covR2CleanupSkipRootOverride(t)
	root := shorttemp.Dir(t)
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
	t.Setenv("PAPERBOAT_DAEMON_SOCK", "")
	canonical := filepath.Join(root, "run", "daemon.sock")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(canonical), 0o700); err != nil {
		t.Fatal(err)
	}
	return root, canonical
}

func covR2CleanupWriteSentinel(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(covR2CleanupSentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func covR2CleanupAssertPreserved(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != covR2CleanupSentinel {
		t.Fatalf("%s changed: data=%q err=%v", path, data, err)
	}
}

func covR2CleanupAssertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s retained: err=%v", path, err)
	}
}

// The address gate runs before any deletion: a relative, wrongly named or
// unclean daemon.sock path is refused as an invalid cleanup address and
// nothing at the implied path is touched.
func TestCovR2CleanupCleanupCanonicalAddressRefusesInvalidAddress(t *testing.T) {
	_, canonical := covR2CleanupCanonical(t)
	runDir := filepath.Dir(canonical)
	covR2CleanupWriteSentinel(t, filepath.Join(runDir, "other.sock"))
	covR2CleanupWriteSentinel(t, canonical+".lock")
	for _, test := range []struct {
		name     string
		address  string
		sentinel string
	}{
		{"relative", "daemon.sock", ""},
		{"wrong basename", filepath.Join(runDir, "other.sock"), filepath.Join(runDir, "other.sock")},
		{"unclean dotdot", runDir + "/sub/../daemon.sock", canonical + ".lock"},
		{"unclean double slash", runDir + "//daemon.sock", canonical + ".lock"},
		{"empty", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := cleanupCanonicalAddress(context.Background(), test.address)
			if err == nil || err.Error() != "invalid daemon cleanup address" {
				t.Fatalf("address %q: err = %v, want invalid daemon cleanup address", test.address, err)
			}
			if test.sentinel != "" {
				covR2CleanupAssertPreserved(t, test.sentinel)
			}
		})
	}
}

// A clean absolute daemon.sock outside the canonical namespace is refused
// even when PAPERBOAT_DAEMON_SOCK points at it: the environment override
// never widens what cleanup may delete.
func TestCovR2CleanupCleanupCanonicalAddressRefusesNonCanonicalNamespace(t *testing.T) {
	_, canonical := covR2CleanupCanonical(t)
	outsideDir := shorttemp.Dir(t)
	if err := os.Chmod(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outsideDir, "daemon.sock")
	covR2CleanupWriteSentinel(t, outside+".lock")
	t.Setenv("PAPERBOAT_DAEMON_SOCK", outside)
	if got := canonicalSocketAddress(); got != canonical {
		t.Fatalf("setup: canonical = %q, want %q (PAPERBOAT_DAEMON_SOCK must be ignored)", got, canonical)
	}
	for _, address := range []string{outside, "unix://" + outside} {
		err := cleanupCanonicalAddress(context.Background(), address)
		if err == nil || err.Error() != "invalid daemon cleanup namespace" {
			t.Fatalf("address %q: err = %v, want invalid daemon cleanup namespace", address, err)
		}
		covR2CleanupAssertPreserved(t, outside+".lock")
	}
}

// The canonical address, with its unix:// prefix, is accepted and its lock
// removed; the emptied runtime directory goes with it.
func TestCovR2CleanupCleanupCanonicalAddressAcceptsCanonicalWithUnixPrefix(t *testing.T) {
	_, canonical := covR2CleanupCanonical(t)
	covR2CleanupWriteSentinel(t, canonical+".lock")
	if err := cleanupCanonicalAddress(context.Background(), "unix://"+canonical); err != nil {
		t.Fatalf("canonical cleanup: %v", err)
	}
	covR2CleanupAssertGone(t, canonical+".lock")
	covR2CleanupAssertGone(t, filepath.Dir(canonical))
}

// A nil context is refused by name and a cancelled context stops the
// cleanup; in both cases the canonical lock and directory survive.
func TestCovR2CleanupCleanupUnusedAddressesRefusesNilAndCancelled(t *testing.T) {
	for _, test := range []struct {
		name      string
		cancelled bool
	}{
		{"nil context", false},
		{"cancelled context", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, canonical := covR2CleanupCanonical(t)
			covR2CleanupWriteSentinel(t, canonical+".lock")
			var ctx context.Context
			if test.cancelled {
				cancelled, cancel := context.WithCancel(context.Background())
				cancel()
				ctx = cancelled
			}
			err := CleanupUnusedAddresses(ctx)
			if test.cancelled {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
			} else if err == nil || err.Error() != "missing daemon cleanup context" {
				t.Fatalf("err = %v, want missing daemon cleanup context", err)
			}
			covR2CleanupAssertPreserved(t, canonical+".lock")
			if info, err := os.Stat(filepath.Dir(canonical)); err != nil || !info.IsDir() {
				t.Fatalf("runtime directory removed: info=%v err=%v", info, err)
			}
		})
	}
}

// With a live context the public entry removes the canonical lock (and the
// emptied runtime directory), ignoring a PAPERBOAT_DAEMON_SOCK override
// that points at a different socket whose lock must survive.
func TestCovR2CleanupCleanupUnusedAddressesRemovesCanonicalLock(t *testing.T) {
	_, canonical := covR2CleanupCanonical(t)
	covR2CleanupWriteSentinel(t, canonical+".lock")
	outsideDir := shorttemp.Dir(t)
	if err := os.Chmod(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outsideDir, "daemon.sock")
	covR2CleanupWriteSentinel(t, outside+".lock")
	t.Setenv("PAPERBOAT_DAEMON_SOCK", outside)
	if err := CleanupUnusedAddresses(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	covR2CleanupAssertGone(t, canonical+".lock")
	covR2CleanupAssertGone(t, filepath.Dir(canonical))
	covR2CleanupAssertPreserved(t, outside+".lock")
}

// cleanupAddresses yields exactly the canonical socket in a normal layout,
// and refuses instead of cleaning "" when the canonical location is
// unavailable (socket path over the Unix limit); that refusal propagates
// through both public entries.
func TestCovR2CleanupCleanupAddressesReturnsCanonicalOrRefuses(t *testing.T) {
	t.Run("canonical", func(t *testing.T) {
		root, canonical := covR2CleanupCanonical(t)
		outside := filepath.Join(shorttemp.Dir(t), "daemon.sock")
		t.Setenv("PAPERBOAT_DAEMON_SOCK", outside)
		addresses, err := cleanupAddresses()
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(root, "run", "daemon.sock")
		if len(addresses) != 1 || addresses[0] != want || addresses[0] != canonical || addresses[0] != canonicalSocketAddress() {
			t.Fatalf("addresses = %v, want [%q]", addresses, want)
		}
	})
	t.Run("unavailable when socket path too long", func(t *testing.T) {
		covR2CleanupSkipRootOverride(t)
		longRoot := "/" + strings.Repeat("a", 120)
		t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", longRoot)
		t.Setenv("PAPERBOAT_DAEMON_SOCK", "")
		if got := canonicalSocketAddress(); got != "" {
			t.Fatalf("canonical = %q, want empty for an over-long socket path", got)
		}
		addresses, err := cleanupAddresses()
		if err == nil || err.Error() != "daemon socket location is not available" {
			t.Fatalf("cleanupAddresses err = %v, want daemon socket location is not available", err)
		}
		if len(addresses) != 0 {
			t.Fatalf("addresses = %v, want none", addresses)
		}
		if err := CleanupUnusedAddresses(context.Background()); err == nil || err.Error() != "daemon socket location is not available" {
			t.Fatalf("CleanupUnusedAddresses err = %v, want daemon socket location is not available", err)
		}
		err = cleanupCanonicalAddress(context.Background(), filepath.Join(longRoot, "run", "daemon.sock"))
		if err == nil || err.Error() != "daemon socket location is not available" {
			t.Fatalf("cleanupCanonicalAddress err = %v, want daemon socket location is not available", err)
		}
	})
}
