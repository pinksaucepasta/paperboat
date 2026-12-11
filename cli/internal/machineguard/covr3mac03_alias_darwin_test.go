//go:build darwin

package machineguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestCovR3Mac03DarwinAliasExistsProbesLoopback pins the unprivileged probe:
// the always-present loopback address reports configured, a never-aliased
// machine-range address reports absent with no error (EADDRNOTAVAIL is an
// expected outcome, not a failure).
//
// Mutation: inverting the EADDRNOTAVAIL branch at protection_darwin.go:68-70
// makes the absent address report configured (or error), failing this test.
func TestCovR3Mac03DarwinAliasExistsProbesLoopback(t *testing.T) {
	covR3mac03Cases := []struct {
		covR3mac03Address string
		covR3mac03Want    bool
	}{
		{covR3mac03Address: "127.0.0.1", covR3mac03Want: true},
		{covR3mac03Address: "127.100.253.68", covR3mac03Want: false},
	}
	for _, covR3mac03Case := range covR3mac03Cases {
		covR3mac03Got, covR3mac03Err := darwinAliasExists(covR3mac03Case.covR3mac03Address)
		if covR3mac03Err != nil {
			t.Fatalf("probe %s: %v", covR3mac03Case.covR3mac03Address, covR3mac03Err)
		}
		if covR3mac03Got != covR3mac03Case.covR3mac03Want {
			t.Fatalf("probe %s = %v, want %v", covR3mac03Case.covR3mac03Address, covR3mac03Got, covR3mac03Case.covR3mac03Want)
		}
	}
}

// TestCovR3Mac03EnsureAliasLockedLoopbackShortcut pins the one branch of
// darwinEnsureAliasLocked that needs no privilege: canonical loopback is
// accepted before any probe or journal access, so a nil alias/active map must
// not matter and no journal file may be written.
//
// Mutation: deleting the shortcut at protection_darwin.go:83-85 makes
// 127.0.0.1 fall through to the exists-but-unjournalled refusal at :90-92.
func TestCovR3Mac03EnsureAliasLockedLoopbackShortcut(t *testing.T) {
	covR3mac03Dir := t.TempDir()
	covR3mac03ResetDarwinPlatform(t, covR3mac03Dir, nil, nil)
	darwinPlatform.Lock()
	covR3mac03Err := darwinEnsureAliasLocked(context.Background(), "127.0.0.1")
	darwinPlatform.Unlock()
	if covR3mac03Err != nil {
		t.Fatalf("canonical loopback shortcut refused: %v", covR3mac03Err)
	}
	if darwinPlatform.aliases != nil {
		t.Fatalf("shortcut journalled an alias: %v, want untouched nil map", darwinPlatform.aliases)
	}
	if _, covR3mac03Err := os.Stat(filepath.Join(covR3mac03Dir, "aliases.json")); !os.IsNotExist(covR3mac03Err) {
		t.Fatalf("shortcut wrote a journal, stat error = %v", covR3mac03Err)
	}
}
