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

// TestPFEnableTokenLoss checks that when pfctl -E succeeds but the returned token cannot be recorded, the
// enable is released again, so PF is never left enabled with a reference nothing can retire. It needs the authorized
// root PF target and skips elsewhere. The token path is a directory, which atomicfile.Write refuses even for root.
func TestPFEnableTokenLoss(t *testing.T) {
	if os.Getenv("PAPERBOAT_GUARD_DARWIN_TEST") != "1" {
		t.Skip("requires explicitly authorized macOS PF target")
	}
	if os.Geteuid() != 0 {
		t.Skip("protected PF enable-token fixture requires root")
	}
	testCtx, testCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer testCancel()

	oldAnchor, oldPrefix := darwinAnchor, darwinPrefix
	darwinAnchor = "com.apple/000.paperboat-covr3mac03-guard"
	darwinPrefix = ""
	defer func() {
		darwinAnchor = oldAnchor
		darwinPrefix = oldPrefix
	}()
	// stdout only, as TestDarwinGuardKernel: stderr carries the ALTQ banner and a DIOCGETRULES line for a missing anchor.
	testExisting, testErr := exec.CommandContext(testCtx, "/sbin/pfctl", "-a", darwinAnchor, "-sr").Output()
	if testErr != nil || strings.TrimSpace(string(testExisting)) != "" {
		t.Fatalf("test anchor already exists or cannot be inspected: %v", testErr)
	}
	testInfo, testErr := darwinRun(testCtx, "", "/sbin/pfctl", "-s", "info")
	if testErr != nil {
		t.Fatalf("read PF status: %v", testErr)
	}
	wasEnabled := strings.Contains(string(testInfo), "Status: Enabled")

	fixtureStateDir := t.TempDir()
	testTokenPath := filepath.Join(fixtureStateDir, "pf-enable-token")
	if testErr := os.Mkdir(testTokenPath, 0o700); testErr != nil {
		t.Fatal(testErr)
	}
	resetDarwinPlatform(t, fixtureStateDir)

	defer func() {
		_, _ = darwinRun(testCtx, "", "/sbin/pfctl", "-a", darwinAnchor, "-F", "all")
		if testData, testErr := os.ReadFile(testTokenPath); testErr == nil {
			if testToken := strings.TrimSpace(string(testData)); testToken != "" {
				_, _ = darwinRun(testCtx, "", "/sbin/pfctl", "-X", testToken)
			}
		}
		infoNow, errNow := darwinRun(testCtx, "", "/sbin/pfctl", "-s", "info")
		enabledNow := errNow == nil && strings.Contains(string(infoNow), "Status: Enabled")
		switch {
		case wasEnabled && !enabledNow:
			_, _ = darwinRun(testCtx, "", "/sbin/pfctl", "-E")
		case !wasEnabled && enabledNow:
			_, _ = darwinRun(testCtx, "", "/sbin/pfctl", "-d")
		}
	}()

	if wasEnabled {
		if _, testErr := darwinRun(testCtx, "", "/sbin/pfctl", "-d"); testErr != nil {
			t.Fatalf("disable PF for the repro: %v", testErr)
		}
		testInfo, testErr = darwinRun(testCtx, "", "/sbin/pfctl", "-s", "info")
		if testErr != nil || strings.Contains(string(testInfo), "Status: Enabled") {
			t.Fatalf("PF still enabled after pfctl -d, refusing to run an invalid repro: %v", testErr)
		}
	}

	testErr = applyProtection(testCtx, Config{StateDir: fixtureStateDir, LoopbackCIDR: "127.100.0.0/16"}, nil)
	if testErr == nil || !strings.Contains(testErr.Error(), "record the PF enable reference") {
		t.Fatalf("precondition: want the token-recording failure from protection_darwin.go:151-153, got %v", testErr)
	}
	afterInfo, testErr := darwinRun(testCtx, "", "/sbin/pfctl", "-s", "info")
	if testErr != nil {
		t.Fatalf("read PF status after failed apply: %v", testErr)
	}
	enabledAfter := strings.Contains(string(afterInfo), "Status: Enabled")
	tokenData, tokenErr := os.ReadFile(testTokenPath)
	tokenRecorded := tokenErr == nil && strings.TrimSpace(string(tokenData)) != ""
	if enabledAfter && !tokenRecorded {
		t.Fatalf("BUG: pfctl -E succeeded but recording pf-enable-token failed, leaving PF enabled with no token for retirePlatform to pfctl -X (protection_darwin.go:138-153, :323-332)")
	}
}
