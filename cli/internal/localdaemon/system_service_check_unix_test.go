//go:build darwin || linux

package localdaemon

import (
	"context"
	"errors"

	"path/filepath"
	"testing"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Non-root commands write no unit file: the privileged install step owns the daemon unit. They only check it.
func TestInstallSystemServiceOnlyChecksTheUnit(t *testing.T) {
	root := t.TempDir()
	original, originalDisabled := inspectSystemService, daemonServiceDisabled
	t.Cleanup(func() { inspectSystemService, daemonServiceDisabled = original, originalDisabled })
	originalRestart, restarts := restartBoundDaemon, 0
	t.Cleanup(func() { restartBoundDaemon = originalRestart })
	restartBoundDaemon = func(context.Context) error { restarts++; return nil }
	disabled := false
	daemonServiceDisabled = func(context.Context) bool { return disabled }
	installed := false
	inspectSystemService = func(context.Context, string) (ServiceState, error) { return ServiceState{Installed: installed}, nil }
	if err := InstallSystemService(context.Background(), "/usr/local/bin/pb", filepath.Join(root, "config.json"), "https://example.test"); !errors.Is(err, ErrSystemServiceMissing) {
		t.Fatalf("missing unit: err = %v", err)
	}
	installed = true
	restore, err := ReplaceSystemService(context.Background(), "/usr/local/bin/pb", "", "", "1.2.3")
	if err != nil || restore == nil || restore(context.Background()) != nil {
		t.Fatalf("installed unit: err = %v", err)
	}
	if restarts != 0 {
		t.Fatalf("an install that already restarted the daemon restarted it again (%d)", restarts)
	}
	if _, err := ReplaceSystemService(context.Background(), "/usr/local/bin/pb", "", "", ""); err != nil || restarts != 1 {
		t.Fatalf("binding a new enrollment: restarts = %d, err = %v", restarts, err)
	}
	disabled = true
	if _, err := ReplaceSystemService(context.Background(), "/usr/local/bin/pb", "", "", ""); !errors.Is(err, hostservice.ErrServiceDisabled) {
		t.Fatalf("disabled unit: err = %v", err)
	}
}
