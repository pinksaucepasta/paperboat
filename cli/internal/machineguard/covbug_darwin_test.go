//go:build darwin

package machineguard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests that pin two product bugs (found by the round-3 coverage work); they fail on current code.

func covBugResetDarwinPlatform(t *testing.T, covR3mac03StateDir string, covR3mac03Aliases, covR3mac03Active map[string]bool) {
	t.Helper()
	darwinPlatform.Lock()
	covR3mac03OldCfg := darwinPlatform.cfg
	covR3mac03OldAliases := darwinPlatform.aliases
	covR3mac03OldActive := darwinPlatform.active
	covR3mac03OldRetiring := darwinPlatform.retiring
	darwinPlatform.cfg = Config{StateDir: covR3mac03StateDir}
	darwinPlatform.aliases = covR3mac03Aliases
	darwinPlatform.active = covR3mac03Active
	darwinPlatform.retiring = false
	darwinPlatform.Unlock()
	t.Cleanup(func() {
		darwinPlatform.Lock()
		defer darwinPlatform.Unlock()
		darwinPlatform.cfg = covR3mac03OldCfg
		darwinPlatform.aliases = covR3mac03OldAliases
		darwinPlatform.active = covR3mac03OldActive
		darwinPlatform.retiring = covR3mac03OldRetiring
	})
}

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
	covBugResetDarwinPlatform(t, covR3mac03Dir, nil, nil)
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

// TestCovR3Mac03BugPFEnableTokenLoss is a minimal failing test for the
// BUG? row in triage-mac03.md: in applyProtection, if /sbin/pfctl -E succeeds
// but recording the returned token fails (protection_darwin.go:138-153), PF
// stays enabled with no pf-enable-token on disk, so retirePlatformWithin
// (:323-332) can never pfctl -X it — a leaked PF enable.
//
// There is no seam for darwinRun/pfctl, so this reproduces only on the
// explicitly authorised root PF rig (the TestDarwinGuardKernel gate); on a
// normal unprivileged runner it skips exactly like that test. The token path
// is a directory, which atomicfile.Write deterministically refuses even for
// root, so the -E at :138 succeeds and the token write at :151 must fail.
//
// Expected fixed behaviour: applyProtection rolls the enable back
// (pfctl -X with the just-returned token) or otherwise does not leave PF
// enabled without a recorded token.
func TestCovR3Mac03BugPFEnableTokenLoss(t *testing.T) {
	if os.Getenv("PAPERBOAT_GUARD_DARWIN_TEST") != "1" {
		t.Skip("requires explicitly authorized macOS PF target")
	}
	if os.Geteuid() != 0 {
		t.Skip("protected PF enable-token fixture requires root")
	}
	covR3mac03Ctx, covR3mac03Cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer covR3mac03Cancel()

	covR3mac03OldAnchor, covR3mac03OldPrefix := darwinAnchor, darwinPrefix
	darwinAnchor = "com.apple/000.paperboat-covr3mac03-guard"
	darwinPrefix = ""
	defer func() {
		darwinAnchor = covR3mac03OldAnchor
		darwinPrefix = covR3mac03OldPrefix
	}()
	// stdout only, as TestDarwinGuardKernel: stderr carries the ALTQ banner and a DIOCGETRULES line for a missing anchor.
	covR3mac03Existing, covR3mac03Err := exec.CommandContext(covR3mac03Ctx, "/sbin/pfctl", "-a", darwinAnchor, "-sr").Output()
	if covR3mac03Err != nil || strings.TrimSpace(string(covR3mac03Existing)) != "" {
		t.Fatalf("test anchor already exists or cannot be inspected: %v", covR3mac03Err)
	}
	covR3mac03Info, covR3mac03Err := darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-s", "info")
	if covR3mac03Err != nil {
		t.Fatalf("read PF status: %v", covR3mac03Err)
	}
	covR3mac03WasEnabled := strings.Contains(string(covR3mac03Info), "Status: Enabled")

	covR3mac03StateDir := t.TempDir()
	covR3mac03TokenPath := filepath.Join(covR3mac03StateDir, "pf-enable-token")
	if covR3mac03Err := os.Mkdir(covR3mac03TokenPath, 0o700); covR3mac03Err != nil {
		t.Fatal(covR3mac03Err)
	}
	covBugResetDarwinPlatform(t, covR3mac03StateDir, nil, nil)

	defer func() {
		_, _ = darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-a", darwinAnchor, "-F", "all")
		if covR3mac03Data, covR3mac03Err := os.ReadFile(covR3mac03TokenPath); covR3mac03Err == nil {
			if covR3mac03Token := strings.TrimSpace(string(covR3mac03Data)); covR3mac03Token != "" {
				_, _ = darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-X", covR3mac03Token)
			}
		}
		covR3mac03InfoNow, covR3mac03ErrNow := darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-s", "info")
		covR3mac03EnabledNow := covR3mac03ErrNow == nil && strings.Contains(string(covR3mac03InfoNow), "Status: Enabled")
		switch {
		case covR3mac03WasEnabled && !covR3mac03EnabledNow:
			_, _ = darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-E")
		case !covR3mac03WasEnabled && covR3mac03EnabledNow:
			_, _ = darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-d")
		}
	}()

	if covR3mac03WasEnabled {
		if _, covR3mac03Err := darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-d"); covR3mac03Err != nil {
			t.Fatalf("disable PF for the repro: %v", covR3mac03Err)
		}
		covR3mac03Info, covR3mac03Err = darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-s", "info")
		if covR3mac03Err != nil || strings.Contains(string(covR3mac03Info), "Status: Enabled") {
			t.Fatalf("PF still enabled after pfctl -d, refusing to run an invalid repro: %v", covR3mac03Err)
		}
	}

	covR3mac03Err = applyProtection(covR3mac03Ctx, Config{StateDir: covR3mac03StateDir, LoopbackCIDR: "127.100.0.0/16"}, nil)
	if covR3mac03Err == nil || !strings.Contains(covR3mac03Err.Error(), "record the PF enable reference") {
		t.Fatalf("precondition: want the token-recording failure from protection_darwin.go:151-153, got %v", covR3mac03Err)
	}
	covR3mac03AfterInfo, covR3mac03Err := darwinRun(covR3mac03Ctx, "", "/sbin/pfctl", "-s", "info")
	if covR3mac03Err != nil {
		t.Fatalf("read PF status after failed apply: %v", covR3mac03Err)
	}
	covR3mac03EnabledAfter := strings.Contains(string(covR3mac03AfterInfo), "Status: Enabled")
	covR3mac03TokenData, covR3mac03TokenErr := os.ReadFile(covR3mac03TokenPath)
	covR3mac03TokenRecorded := covR3mac03TokenErr == nil && strings.TrimSpace(string(covR3mac03TokenData)) != ""
	if covR3mac03EnabledAfter && !covR3mac03TokenRecorded {
		t.Fatalf("BUG: pfctl -E succeeded but recording pf-enable-token failed, leaving PF enabled with no token for retirePlatformWithin to pfctl -X (protection_darwin.go:138-153, :323-332)")
	}
}
