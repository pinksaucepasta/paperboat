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
// firewall app does to it) and its lo0 alias removed, and puts both back within its check bound with no daemon
// apply. The GitHub "cli root on macOS" job runs it as root. It uses its own anchor and blocks only its own address.
func TestRealPFPolicyRestoredAfterAnotherProgramRemovesIt(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for pfctl and ifconfig")
	}
	const address = redirectListenIP
	previousAnchor, previousPrefix := darwinAnchor, darwinPrefix
	darwinAnchor, darwinPrefix = "com.apple/000.paperboat-watch-test", "{ 127.100.253.80 "+address+" }"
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
	lease := &guardedLease{ip: "127.100.253.80", port: 47080, uid: "501"}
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

// On real PF: pfGeneration stands still while nobody touches PF and moves on every kind of change the check looks for, in
// the guard's anchor, in another anchor and in PF itself. A macOS that changes PF's structures fails here.
func TestRealPFGenerationMovesOnEveryChange(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for pfctl")
	}
	pfctl := func(input string, args ...string) string {
		t.Helper()
		command := exec.Command("/sbin/pfctl", args...)
		command.Stdin = strings.NewReader(input)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("pfctl %q: %v: %s", args, err, output)
		}
		return string(output)
	}
	const anchor = "com.apple/001.paperboat-generation-test"
	t.Cleanup(func() { _ = exec.Command("/sbin/pfctl", "-a", anchor, "-F", "all").Run() })
	token := ""
	filter := "block drop quick on lo0 inet from any to 127.100.253.90\n"
	last := ""
	for _, step := range []struct {
		name   string
		change func()
		moves  bool
	}{
		{"start", func() {}, true},
		{"nothing", func() {}, false},
		{"reading the rules", func() { pfctl("", "-a", anchor, "-sr"); pfctl("", "-s", "info") }, false},
		{"filter rule loaded", func() { pfctl(filter, "-a", anchor, "-f", "-") }, true},
		{"same rule loaded again", func() { pfctl(filter, "-a", anchor, "-f", "-") }, true},
		{"redirect loaded", func() {
			pfctl("rdr pass on lo0 inet proto tcp from any to 127.100.253.90 port 80 -> 127.0.0.1 port 8080\n", "-a", anchor, "-N", "-f", "-")
		}, true},
		{"nested anchor loaded", func() { pfctl(filter, "-a", anchor+"/child", "-f", "-") }, true},
		{"nested anchor flushed", func() { pfctl("", "-a", anchor+"/child", "-F", "rules") }, true},
		{"anchor flushed", func() { pfctl("", "-a", anchor, "-F", "rules") }, true},
		{"PF enabled", func() {
			for line := range strings.Lines(pfctl("", "-E")) {
				if value, ok := strings.CutPrefix(strings.TrimSpace(line), "Token :"); ok {
					token = strings.TrimSpace(value)
				}
			}
		}, !strings.Contains(pfctl("", "-s", "info"), "Status: Enabled")},
	} {
		step.change()
		generation, err := pfGeneration()
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if moved := generation != last; moved != step.moves {
			t.Errorf("%s: moved=%v, want %v\nbefore:\n%safter:\n%s", step.name, moved, step.moves, last, generation)
		}
		last = generation
	}
	if token != "" {
		pfctl("", "-X", token)
	}
}
