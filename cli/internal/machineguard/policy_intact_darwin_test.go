//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeDarwinRun replaces pfctl and ifconfig (both need root) with answers from pf, recording every call.
func fakeDarwinRun(t *testing.T, pf map[string]string) *[]string {
	t.Helper()
	var calls []string
	var mu sync.Mutex
	previous := darwinRun
	darwinRun = func(_ context.Context, _ string, program string, args ...string) ([]byte, error) {
		call := filepath.Base(program) + " " + strings.Join(args, " ")
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call)
		return []byte(pf[call]), nil
	}
	previousValidate := darwinValidate
	darwinValidate = func(ctx context.Context) (bool, error) {
		calls = append(calls, "validate")
		switch {
		case strings.Contains(pf["pfctl -s Interfaces"], "(skip)"):
			return false, errors.New("PF is set to skip lo0")
		case !strings.Contains(pf["pfctl -sr"], "\n"+`anchor "com.apple/*" all`): // not the scrub-anchor line
			return true, nil
		}
		return false, nil
	}
	previousGeneration := pfGeneration
	pfGeneration = func() (string, error) { return "", errors.New("no PF in this test") }
	t.Cleanup(func() { darwinRun, darwinValidate, pfGeneration = previous, previousValidate, previousGeneration })
	return &calls
}

// resetDarwinPlatform gives the test the package's platform state for a guard with stateDir, and puts it back after.
func resetDarwinPlatform(t *testing.T, stateDir string) {
	t.Helper()
	darwinPlatform.Lock()
	previousDir, previousAliased := darwinPlatform.stateDir, darwinPlatform.aliased
	darwinPlatform.stateDir, darwinPlatform.aliased = stateDir, false
	darwinPlatform.Unlock()
	t.Cleanup(func() {
		darwinPlatform.Lock()
		defer darwinPlatform.Unlock()
		darwinPlatform.stateDir, darwinPlatform.aliased = previousDir, previousAliased
	})
}

// An apply with any number of machines has the one listen address on lo0, journaled first so a crash still cleans it up
// (also after another program removed it: ifconfig lo0 -alias). Without a lease it goes, and an address that is there
// without the guard's journal is another program's.
func TestDarwinApplyKeepsOneAddress(t *testing.T) {
	dir := t.TempDir()
	resetDarwinPlatform(t, dir)
	leases := []*guardedLease{{ip: "127.100.253.70", port: 80, uid: "501"}, {ip: "127.100.253.71", port: 80, uid: "501"}, {ip: "127.100.130.7", port: 22, uid: "501"}}
	calls := fakeDarwinRun(t, map[string]string{
		"pfctl -sr":     "scrub-anchor \"com.apple/*\" all\nanchor \"com.apple/*\" all\n",
		"pfctl -s info": "Status: Enabled\n",
	})
	previousHooks, previousPresent := darwinTranslationHooks, darwinAliasPresent
	present := false
	darwinTranslationHooks = func(context.Context) error { return nil }
	darwinAliasPresent = func(string) (bool, error) { return present, nil }
	t.Cleanup(func() { darwinTranslationHooks, darwinAliasPresent = previousHooks, previousPresent })
	const add, remove = "ifconfig lo0 alias " + redirectListenIP + " netmask 255.255.255.255", "ifconfig lo0 -alias " + redirectListenIP
	for _, step := range []struct {
		name     string
		present  bool
		leases   []*guardedLease
		want     []string
		journal  bool
		conflict bool
	}{
		{"three leases", false, leases, []string{add}, true, false},
		{"the same again", true, leases, nil, true, false},
		{"removed by another program", false, leases, []string{add}, true, false},
		{"no lease", true, nil, []string{remove}, false, false},
		{"still none", false, nil, nil, false, false},
		{"another program's address", true, leases, nil, false, true},
	} {
		*calls, present = nil, step.present
		if err := applyProtection(t.Context(), Config{StateDir: dir}, step.leases); (err != nil) != step.conflict {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := slices.DeleteFunc(slices.Clone(*calls), func(call string) bool { return !strings.HasPrefix(call, "ifconfig") }); !slices.Equal(got, step.want) {
			t.Fatalf("%s: %q, want %q", step.name, got, step.want)
		}
		if _, err := os.Stat(darwinAliasJournal(dir)); (err == nil) != step.journal {
			t.Fatalf("%s: journal: %v, want it there: %v", step.name, err, step.journal)
		}
	}
}

// The check only reads PF and lo0: with everything as applied it reports intact, and each removal on its own (a
// changed anchor, a root ruleset that no longer reaches it or skips lo0, translation rules that skip its rdr rules, PF
// disabled, a missing alias) reports it missing. None of them loads, enables or flushes anything.
func TestDarwinProtectionIntactReadsWithoutReloading(t *testing.T) {
	resetDarwinPlatform(t, t.TempDir())
	anchorFilter := "pfctl -a " + darwinAnchor + " -sr"
	anchorNat := "pfctl -a " + darwinAnchor + " -s nat"
	sshNat := "pfctl -a " + darwinAnchor + darwinSSHAnchor + " -s nat"
	const lease = "127.100.253.71"
	good := func() map[string]string {
		return map[string]string{
			anchorFilter:    "block drop quick on ! lo0 inet from any to 127.100.0.0/16\n",
			anchorNat:       "",
			sshNat:          "nat on lo0 inet proto tcp from 127.0.0.1 port 50001 to 127.0.0.1 port 22 -> 127.0.3.200\n",
			"pfctl -sr":     "scrub-anchor \"com.apple/*\" all fragment reassemble\nanchor \"com.apple/*\" all\n",
			"pfctl -s nat":  "nat-anchor \"com.apple/*\" all\nrdr-anchor \"com.apple/*\" all\n",
			"pfctl -s info": "Status: Enabled for 0 days 00:01:00\n",
			"aliases":       "present",
		}
	}
	// darwinValidate stands in for darwinValidatePolicy (pfpolicy_test.go covers its parsing): the fake reports what it
	// reports for the root rules and lo0's skip flag.
	cases := map[string]struct {
		change  func(map[string]string)
		missing bool
		err     bool
	}{
		"nothing changed":       {func(map[string]string) {}, false, false},
		"managed SSH flushed":   {func(pf map[string]string) { pf[sshNat] = "" }, true, false},
		"anchor flushed":        {func(pf map[string]string) { pf[anchorFilter] = "" }, true, false},
		"root reloaded":         {func(pf map[string]string) { pf["pfctl -sr"] = "scrub-anchor \"com.apple/*\" all fragment reassemble\n" }, true, false},
		"lo0 skipped":           {func(pf map[string]string) { pf["pfctl -s Interfaces"] = "lo0 (skip)" }, true, true},
		"translation reloaded":  {func(pf map[string]string) { pf["pfctl -s nat"] = "nat-anchor \"com.apple/*\" all\n" }, true, false},
		"pf disabled":           {func(pf map[string]string) { pf["pfctl -s info"] = "Status: Disabled\n" }, true, false},
		"machine alias removed": {func(pf map[string]string) { pf["aliases"] = "" }, true, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			pf := good()
			calls := fakeDarwinRun(t, pf)
			previous := darwinAliasPresent
			darwinAliasPresent = func(string) (bool, error) { return pf["aliases"] != "", nil }
			t.Cleanup(func() { darwinAliasPresent = previous })
			applied, err := darwinAnchorRules(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			darwinPlatform.Lock()
			darwinPlatform.applied, darwinPlatform.sshApplied, darwinPlatform.verified = applied, pf[sshNat], ""
			darwinPlatform.Unlock()
			t.Cleanup(func() {
				darwinPlatform.Lock()
				darwinPlatform.applied, darwinPlatform.sshApplied = "", ""
				darwinPlatform.Unlock()
			})
			c.change(pf)
			*calls = nil
			intact, err := protectionIntact(context.Background(), Config{}, []*guardedLease{{ip: lease, port: 8080}})
			if intact == c.missing || (err != nil) != c.err {
				t.Fatalf("intact=%v err=%v, want intact=%v and error=%v", intact, err, !c.missing, c.err)
			}
			for _, call := range *calls {
				if fields := strings.Fields(call); slices.ContainsFunc(fields, func(f string) bool { return f == "-f" || f == "-E" || f == "-F" || f == "-R" || f == "-N" }) || fields[0] == "ifconfig" {
					t.Fatalf("the check changed PF or lo0: %q", call)
				}
			}
		})
	}
}

// Another program flushes the managed SSH rules while the guard loads them: before the guard reads them back, the load
// fails (and is tried again); after it, the next check does not take the policy for checked.
func TestDarwinSSHRulesFlushedWhileLoaded(t *testing.T) {
	resetDarwinPlatform(t, t.TempDir())
	const rule = "nat on lo0 inet proto tcp from 127.0.0.1 port 50001 to 127.0.0.1 port 22 -> 127.0.3.200\n"
	read := "pfctl -a " + darwinAnchor + darwinSSHAnchor + " -s nat"
	pf := map[string]string{read: rule}
	fakeDarwinRun(t, pf)
	ssh := 1
	generation := func() string { return fmt.Sprintf("\"\" 1/1\n%q %d/1\n", darwinAnchor+darwinSSHAnchor, ssh) }
	pfGeneration = func() (string, error) { return generation(), nil }
	run := darwinRun
	flushAfterRead := false
	darwinRun = func(ctx context.Context, input, program string, args ...string) ([]byte, error) {
		output, err := run(ctx, input, program, args...)
		switch call := strings.Join(args, " "); {
		case strings.HasSuffix(call, "-f -"):
			ssh++
		case strings.HasSuffix(call, "-s nat") && flushAfterRead:
			ssh++
		}
		return output, err
	}
	t.Cleanup(func() {
		darwinPlatform.Lock()
		darwinPlatform.sshApplied, darwinPlatform.verified = "", ""
		darwinPlatform.Unlock()
	})
	load := func() error {
		darwinPlatform.verified = generation()
		return applySSHSources(t.Context(), rule)
	}
	if err := load(); err != nil || darwinPlatform.verified != generation() {
		t.Fatalf("undisturbed: %v, verified %q, want %q", err, darwinPlatform.verified, generation())
	}
	flushAfterRead = true
	if err := load(); err != nil || darwinPlatform.verified == generation() {
		t.Fatalf("flushed after the read-back: %v, taken for checked: %v", err, darwinPlatform.verified == generation())
	}
	pf[read] = ""
	if load() == nil {
		t.Fatal("flushed before the read-back: the load reported success")
	}
}

// While PF's own counters stand still the check starts no process. A moved or unreadable counter, a minute gone by and a
// policy found missing each make it read everything again.
func TestDarwinProtectionIntactReadsPFOnlyAfterAChange(t *testing.T) {
	resetDarwinPlatform(t, t.TempDir())
	filter := "pfctl -a " + darwinAnchor + " -sr"
	pf := map[string]string{
		filter:          "block drop quick on ! lo0 inet from any to 127.100.0.0/16\n",
		"pfctl -sr":     "scrub-anchor \"com.apple/*\" all\nanchor \"com.apple/*\" all\n",
		"pfctl -s nat":  "nat-anchor \"com.apple/*\" all\nrdr-anchor \"com.apple/*\" all\n",
		"pfctl -s info": "Status: Enabled\n",
	}
	calls := fakeDarwinRun(t, pf)
	generation, generationErr := "1", error(nil)
	pfGeneration = func() (string, error) { return generation, generationErr }
	previous := darwinAliasPresent
	aliases := true
	darwinAliasPresent = func(string) (bool, error) { return aliases, nil }
	t.Cleanup(func() { darwinAliasPresent = previous })
	applied, err := darwinAnchorRules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	darwinPlatform.Lock()
	darwinPlatform.applied, darwinPlatform.verified = applied, ""
	darwinPlatform.Unlock()
	t.Cleanup(func() {
		darwinPlatform.Lock()
		darwinPlatform.applied, darwinPlatform.verified = "", ""
		darwinPlatform.Unlock()
	})
	good := pf[filter]
	for _, step := range []struct {
		name          string
		change        func()
		intact, reads bool
	}{
		{"first check", func() {}, true, true},
		{"nothing changed", func() {}, true, false},
		{"alias gone", func() { aliases = false }, false, false},
		{"alias back", func() { aliases = true }, true, false},
		{"counter moved, same rules", func() { generation = "2" }, true, true},
		{"anchor flushed", func() { generation, pf[filter] = "3", "" }, false, true},
		{"still flushed", func() {}, false, true},
		{"rules back", func() { pf[filter] = good }, true, true},
		{"a minute later", func() { darwinPlatform.verifiedAt = darwinPlatform.verifiedAt.Add(-darwinRecheck) }, true, true},
		{"counter unreadable", func() { generationErr = errors.New("refused") }, true, true},
		{"counter still unreadable", func() {}, true, true},
	} {
		step.change()
		*calls = nil
		intact, err := protectionIntact(t.Context(), Config{}, []*guardedLease{{ip: "127.100.253.72", port: 8080}})
		if err != nil || intact != step.intact || (len(*calls) > 0) != step.reads {
			t.Fatalf("%s: intact=%v err=%v calls=%q, want intact=%v and PF read=%v", step.name, intact, err, *calls, step.intact, step.reads)
		}
	}
}
