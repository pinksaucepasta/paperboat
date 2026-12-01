//go:build !windows

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type legacyLaunchctl struct {
	mu        sync.Mutex
	calls     []string
	bootedOut map[string]bool
}

func (l *legacyLaunchctl) Run(_ context.Context, name string, args ...string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, name+" "+strings.Join(args, " "))
	switch {
	case len(args) == 2 && args[0] == "bootout":
		l.bootedOut[args[1]] = true
		return nil
	case len(args) == 2 && args[0] == "print" && l.bootedOut[args[1]]:
		return errors.New("Could not find service in domain for port")
	}
	return nil
}

// 2026.11.19's hostd job (no generation suffix) kept running after an upgrade, holding 127.0.0.1:47281 and the old
// store, so the new hostd could not start. The install boots it out (stopping its process frees the port) and removes
// its declaration; a current generation's job and other accounts' jobs are left alone.
func TestInstallRetiresTheLegacyHostdJobBeforeStartingTheNewOne(t *testing.T) {
	dir := t.TempDir()
	previous := legacyLaunchDaemons
	legacyLaunchDaemons = dir
	t.Cleanup(func() { legacyLaunchDaemons = previous })
	for _, name := range []string{"com.pinksaucepasta.paperboat.hostd.u501.plist", "com.pinksaucepasta.paperboat.hostd.u501.g7.plist", "com.pinksaucepasta.paperboat.hostd.u502.plist"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("<plist/>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	launchctl := &legacyLaunchctl{bootedOut: map[string]bool{}}
	retired, err := retireLegacyMacJobs(context.Background(), launchctl, 501)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(retired, ",") != "com.pinksaucepasta.paperboat.hostd.u501" {
		t.Fatalf("retired %v", retired)
	}
	if !launchctl.bootedOut["system/com.pinksaucepasta.paperboat.hostd.u501"] {
		t.Fatalf("legacy job not booted out: %v", launchctl.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "com.pinksaucepasta.paperboat.hostd.u501.plist")); !os.IsNotExist(err) {
		t.Fatal("legacy declaration left in place")
	}
	for _, kept := range []string{"com.pinksaucepasta.paperboat.hostd.u501.g7.plist", "com.pinksaucepasta.paperboat.hostd.u502.plist"} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Fatalf("%s removed: %v", kept, err)
		}
	}
	// A second install finds nothing left to retire.
	if retired, err := retireLegacyMacJobs(context.Background(), launchctl, 501); err != nil || len(retired) != 0 {
		t.Fatalf("re-run retired %v, %v", retired, err)
	}
}
