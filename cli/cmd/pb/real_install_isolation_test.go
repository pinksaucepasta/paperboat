package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// TestMain's test root keeps every doctor, install and status test off the machine's real Paperboat: the admin pipe
// and the guard socket are this binary's own. Mutation that fails it: TestMain without a test root, or either name
// ignoring it.
func TestCommandTestsNeverReachTheInstalledPaperboat(t *testing.T) {
	if pipe := statedir.AdminPipe(); pipe == `\\.\pipe\paperboat-admin` {
		t.Fatalf("cmd/pb tests dial paperboatd's real admin pipe %s", pipe)
	}
	for _, installed := range []string{`\\.\pipe\PaperboatMachineGuard`, "/run/paperboat-machineguard/control.sock", "/Library/Application Support/Paperboat/machineguard-control/control.sock"} {
		if machineguard.DefaultSocket() == installed {
			t.Fatalf("cmd/pb tests dial the real machine guard %s", installed)
		}
	}
}
