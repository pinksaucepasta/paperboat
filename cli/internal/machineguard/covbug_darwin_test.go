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

// TestCovR3Mac03BugPFEnableTokenLoss checks that when pfctl -E succeeds but the returned token cannot be recorded, the
// enable is released again, so PF is never left enabled with a reference nothing can retire. It needs the authorized
// root PF target and skips elsewhere. The token path is a directory, which atomicfile.Write refuses even for root.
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
	resetDarwinPlatform(t, covR3mac03StateDir)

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
		t.Fatalf("BUG: pfctl -E succeeded but recording pf-enable-token failed, leaving PF enabled with no token for retirePlatform to pfctl -X (protection_darwin.go:138-153, :323-332)")
	}
}
