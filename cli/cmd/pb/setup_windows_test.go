//go:build windows

package main

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// Setup must not run an elevated OpenSSH step before pb.exe is installed (P-08): the prerequisite only names the port.
func TestSetupPrerequisiteDoesNoElevatedOpenSSHStep(t *testing.T) {
	port, err := setupPlatformHostPrerequisites(context.Background())
	if err != nil || port != windowsopenssh.DefaultConfig(nil).Port {
		t.Fatalf("setup prerequisite = %d, %v", port, err)
	}
}
