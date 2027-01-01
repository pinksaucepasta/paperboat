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

// A managed SSH setup failure, an expired preparation budget included, stops the install before the
// service starts. The expired budget is driven with an already-expired context.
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
