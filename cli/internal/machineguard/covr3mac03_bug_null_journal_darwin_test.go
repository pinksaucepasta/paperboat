//go:build darwin

package machineguard

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCovR3Mac03BugNullJournalNilMap is a minimal failing test for the
// BUG? row in triage-mac03.md: a journal containing the literal `null`
// unmarshals without error at protection_darwin.go:46-48 but leaves
// darwinPlatform.aliases nil, so the first assignment at :99
// (darwinEnsureAliasLocked) or :284 (darwinEnsureSSHSourcesLocked) panics,
// and darwinSaveAliases (:57) would also rewrite "null".
//
// Expected fixed behaviour (either is accepted): darwinLoadAliases rejects a
// null journal, or it repairs the map to a non-nil empty map so the journal
// stays assignable. The nil assertion below turns the panic into a clean
// failure naming the bug instead of crashing the package test binary.
func TestCovR3Mac03BugNullJournalNilMap(t *testing.T) {
	covR3mac03Dir := t.TempDir()
	covR3mac03ResetDarwinPlatform(t, covR3mac03Dir, nil, nil)
	if covR3mac03Err := os.WriteFile(filepath.Join(covR3mac03Dir, "aliases.json"), []byte("null\n"), 0o600); covR3mac03Err != nil {
		t.Fatal(covR3mac03Err)
	}
	darwinPlatform.Lock()
	covR3mac03Err := darwinLoadAliases(Config{StateDir: covR3mac03Dir})
	darwinPlatform.Unlock()
	if covR3mac03Err != nil {
		return // fixed by rejecting the null journal
	}
	if darwinPlatform.aliases == nil {
		t.Fatalf("BUG: null journal loaded without error into a nil alias map (protection_darwin.go:46-48); first assignment at :99 panics and darwinSaveAliases rewrites \"null\"")
	}
	darwinPlatform.aliases["127.100.0.4"] = true // assignable, as :99 requires
}
