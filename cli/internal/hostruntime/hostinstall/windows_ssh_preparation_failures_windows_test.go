//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// Restored from main 15fc66e584 TestWindowsSSHPreparationFailuresStopTheInstall, adapted to the one-service
// model. The old guard was prepareWindowsSSHWithinAttempts (deleted with windows_service_plan.go in the p6
// rewrite, bcb3b983ee): every managed-SSH preparation failure, an expired preparation budget included, stopped
// the install wrapped in the step name and the remedy "…then run the command again". The tip's equivalent step
// is setupWindowsSSHD (paperboat_service_windows.go:379), which wraps any windowsopenssh.Setup failure as
// "setting up PaperboatSshd: %w" and InstallService returns before starting the service (line 219). The
// expired-budget case is driven here with an already-expired context: Setup's first step (the read-only
// OpenSSH inventory probe) fails under it and nothing is installed.
//
// PRODUCT BUG (expected to fail on the tip): the universal remedy wording is gone. setupWindowsSSHD adds no
// advice, and the inventory failure it surfaces ("could not read Windows OpenSSH inventory",
// windowsopenssh/inventory_windows.go:20) carries none either, although other Setup failures do (for example
// the winget install failure at provision.go:229 and the MSI download failure at msi.go:131). Fix in product
// code (not here): give the SSH setup failure its remedy again, e.g. wrap in setupWindowsSSHD.
func TestWindowsSSHPreparationFailuresStopTheInstall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	started := time.Now()
	err := setupWindowsSSHD(ctx, testSID)
	if err == nil {
		t.Fatal("an SSH setup without time to run its first step reported success")
	}
	if !errors.Is(err, windowsopenssh.ErrInstallerUnavailable) {
		t.Fatalf("expired-budget failure lost its cause classification: %v", err)
	}
	if !strings.Contains(err.Error(), "setting up PaperboatSshd") {
		t.Fatalf("failure does not name the step: %v", err)
	}
	if !strings.Contains(err.Error(), "run the command again") {
		t.Fatalf("failure does not name the remedy: %v", err)
	}
	if time.Since(started) > 10*time.Second {
		t.Fatalf("the expired-budget failure took %v to stop the setup", time.Since(started))
	}
}
