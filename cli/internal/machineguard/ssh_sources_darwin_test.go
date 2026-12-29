//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func resetSSHSources(t *testing.T, stateDir string, aliases map[string]bool) {
	t.Helper()
	covR3mac03ResetDarwinPlatform(t, stateDir, aliases, nil)
	darwinPlatform.sources = nil
	t.Cleanup(func() { darwinPlatform.sources = nil })
}

// One address is added for the account that connects and removed after it; another owner's alias is never removed, and
// a failed ifconfig leaves nothing active.
func TestDarwinSSHSourcesAreAliasedOnlyWhileNeeded(t *testing.T) {
	resetSSHSources(t, t.TempDir(), map[string]bool{})
	fakeDarwinRun(t, nil)
	const ours, foreign, broken = "127.0.3.200", "127.0.9.200", "127.0.12.200"
	present := map[string]bool{foreign: true}
	var changes []string
	darwinRun = func(_ context.Context, _ string, program string, args ...string) ([]byte, error) { // fakeDarwinRun restores it
		if !strings.HasSuffix(program, "ifconfig") {
			return nil, nil
		}
		changes = append(changes, args[1]+" "+args[2])
		if args[2] == broken {
			return nil, errors.New("ifconfig failed")
		}
		present[args[2]] = args[1] == "alias"
		return nil, nil
	}
	previous := darwinAliasPresent
	darwinAliasPresent = func(address string) (bool, error) { return present[address], nil }
	t.Cleanup(func() { darwinAliasPresent = previous })
	apply := func(addresses ...string) error {
		sources := map[string]bool{}
		for _, address := range addresses {
			sources[address] = true
		}
		return applySSHSources(t.Context(), darwinPlatform.cfg, sources)
	}
	if served := darwinServedAddresses(nil); len(served) != 0 {
		t.Fatalf("an idle Mac needs %q on lo0", served)
	}
	if err := apply(ours, foreign); err != nil {
		t.Fatal(err)
	}
	if want := []string{"alias " + ours}; !slices.Equal(changes, want) {
		t.Fatalf("changes %q, want %q", changes, want)
	}
	if served := darwinServedAddresses(nil); len(served) != 2 || darwinPlatform.aliases[foreign] {
		t.Fatalf("served %q, journal %v", served, darwinPlatform.aliases)
	}
	if err := apply(ours, foreign, broken); err == nil {
		t.Fatal("a failed ifconfig was not reported")
	}
	if served := darwinServedAddresses(nil); slices.Contains(served, broken) || !darwinPlatform.active[ours] || darwinPlatform.active[broken] {
		t.Fatalf("after a failed add: served %q, active %v", served, darwinPlatform.active)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if len(darwinServedAddresses(nil)) != 0 || len(darwinPlatform.active) != 0 || len(darwinPlatform.aliases) != 0 {
		t.Fatalf("after the last session: sources %v, active %v, journal %v", darwinPlatform.sources, darwinPlatform.active, darwinPlatform.aliases)
	}
}

// On real lo0 and PF, as root: an apply removes a journaled address of the old always-present pool, a source is there
// only between its request and its withdrawal, and an apply in between keeps it.
func TestRealSSHSourceIsOnLo0OnlyWhileHeld(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for pfctl and ifconfig")
	}
	const old, source = "127.0.61.200", "127.0.62.200"
	on := func(address string) bool {
		exists, err := darwinAliasExists(address)
		if err != nil {
			t.Fatal(err)
		}
		return exists
	}
	if on(old) || on(source) {
		t.Skip("the test addresses are already configured on lo0")
	}
	previousAnchor, previousPrefix := darwinAnchor, darwinPrefix
	darwinAnchor, darwinPrefix = "com.apple/000.paperboat-source-test", "{ 127.100.253.81 }"
	state := t.TempDir()
	cfg := Config{StateDir: state}
	resetSSHSources(t, state, map[string]bool{old: true})
	t.Cleanup(func() {
		retirePlatformWithin(cfg, 10*time.Second)
		_ = exec.Command("/sbin/pfctl", "-a", darwinAnchor, "-F", "all").Run()
		darwinAnchor, darwinPrefix = previousAnchor, previousPrefix
	})
	if output, err := exec.Command("/sbin/ifconfig", "lo0", "alias", old, "netmask", "255.255.255.255").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if err := applyProtection(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if on(old) || on(source) {
		t.Fatalf("after an apply with no session: old pool address %v, source %v", on(old), on(source))
	}
	started := time.Now()
	if err := applySSHSources(t.Context(), cfg, map[string]bool{source: true}); err != nil {
		t.Fatal(err)
	}
	t.Logf("added in %v", time.Since(started))
	if !on(source) {
		t.Fatal("the source cannot be bound right after its request")
	}
	if err := applyProtection(t.Context(), cfg, nil); err != nil || !on(source) {
		t.Fatalf("an apply during the session: %v, source there %v", err, on(source))
	}
	if err := applySSHSources(t.Context(), cfg, nil); err != nil || on(source) {
		t.Fatalf("after the session: %v, source there %v", err, on(source))
	}
}
