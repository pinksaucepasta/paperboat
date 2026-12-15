//go:build darwin

package machineguard

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// On real PF: the guard notices its anchor flushed (pfctl -a <anchor> -F all, what a pf.conf reload or another
// firewall app does to it) and a lease's lo0 alias removed, and puts both back within its check bound with no daemon
// apply. The GitHub "cli root on macOS" job runs it as root. It uses its own anchor and blocks only its own address.
func TestRealPFPolicyRestoredAfterAnotherProgramRemovesIt(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for pfctl and ifconfig")
	}
	const address = "127.100.253.80"
	previousAnchor, previousPrefix := darwinAnchor, darwinPrefix
	darwinAnchor, darwinPrefix = "com.apple/000.paperboat-watch-test", "{ "+address+" }"
	if existing, err := exec.Command("/sbin/pfctl", "-a", darwinAnchor, "-sr").Output(); err != nil || strings.TrimSpace(string(existing)) != "" {
		t.Fatalf("test anchor already holds rules or cannot be read: %v", err)
	}
	if exists, _ := darwinAliasExists(address); exists {
		t.Skip("the test address is already configured on lo0")
	}
	covR3mac03ResetDarwinPlatform(t, "", nil, nil)
	t.Cleanup(func() {
		darwinPlatform.Lock()
		darwinPlatform.applied = ""
		darwinPlatform.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = darwinRun(ctx, "", "/sbin/pfctl", "-a", darwinAnchor, "-F", "all")
		if exists, _ := darwinAliasExists(address); exists {
			_, _ = darwinRun(ctx, "", "/sbin/ifconfig", "lo0", "-alias", address)
		}
		darwinAnchor, darwinPrefix = previousAnchor, previousPrefix
	})
	lease := &guardedLease{ip: address, port: 47080, uid: "501"}
	state := t.TempDir()
	darwinPlatform.Lock()
	err := darwinLoadAliases(Config{StateDir: state})
	if err == nil {
		err = darwinEnsureAliasLocked(t.Context(), address)
	}
	darwinPlatform.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// Registered before the watch starts, so it runs after the watch stops: aliases and the PF enable token go.
	t.Cleanup(func() { retirePlatformWithin(Config{StateDir: state}, 10*time.Second) })
	g := realPolicyGuard(t, state, lease)

	if _, err := darwinRun(t.Context(), "", "/sbin/pfctl", "-a", darwinAnchor, "-F", "all"); err != nil {
		t.Fatal(err)
	}
	if _, err := darwinRun(t.Context(), "", "/sbin/ifconfig", "lo0", "-alias", address); err != nil {
		t.Fatal(err)
	}
	took := awaitRestore(t, g, func() bool {
		rules, err := exec.Command("/sbin/pfctl", "-a", darwinAnchor, "-sr").Output()
		aliased, _ := darwinAliasExists(address)
		// the fail-closed blocks for the address and its alias are back
		return err == nil && strings.Contains(string(rules), "block drop") && aliased
	})
	t.Logf("flushed anchor and removed alias restored in %v", took)
}
