//go:build darwin

package machineguard

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeDarwinRun replaces pfctl and ifconfig (both need root) with answers from pf, recording every call.
func fakeDarwinRun(t *testing.T, pf map[string]string) *[]string {
	t.Helper()
	var calls []string
	previous := darwinRun
	darwinRun = func(_ context.Context, _ string, program string, args ...string) ([]byte, error) {
		call := filepath.Base(program) + " " + strings.Join(args, " ")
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

// An alias another program removed from lo0 (ifconfig lo0 -alias) is added again by the next apply, journaled first
// so a crash still cleans it up; loopback itself is never aliased.
func TestDarwinApplyRestoresARemovedLeaseAlias(t *testing.T) {
	dir := t.TempDir()
	covR3mac03ResetDarwinPlatform(t, dir, map[string]bool{}, nil)
	calls := fakeDarwinRun(t, nil)
	const removed = "127.100.253.70" // a machine address that is not configured on lo0
	leases := []*guardedLease{{ip: "127.0.0.1", port: 80}, {ip: removed, port: 8080}}
	darwinPlatform.Lock()
	err := darwinRestoreLeaseAliasesLocked(context.Background(), leases)
	darwinPlatform.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ifconfig lo0 alias " + removed + " netmask 255.255.255.255"}; !slices.Equal(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
	data, err := os.ReadFile(filepath.Join(dir, "aliases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal map[string]bool
	if json.Unmarshal(data, &journal) != nil || !journal[removed] {
		t.Fatalf("alias journal %s does not record %s", data, removed)
	}
}

// The check only reads PF and lo0: with everything as applied it reports intact, and each removal on its own (a
// changed anchor, a root ruleset that no longer reaches it or skips lo0, translation rules that skip its rdr rules, PF
// disabled, a missing alias) reports it missing. None of them loads, enables or flushes anything.
func TestDarwinProtectionIntactReadsWithoutReloading(t *testing.T) {
	covR3mac03ResetDarwinPlatform(t, t.TempDir(), map[string]bool{}, nil)
	anchorFilter := "pfctl -a " + darwinAnchor + " -sr"
	anchorNat := "pfctl -a " + darwinAnchor + " -s nat"
	const lease = "127.100.253.71"
	good := func() map[string]string {
		return map[string]string{
			anchorFilter:    "block drop quick on ! lo0 inet from any to 127.100.0.0/16\n",
			anchorNat:       "",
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
			darwinPlatform.applied, darwinPlatform.verified = applied, ""
			darwinPlatform.Unlock()
			t.Cleanup(func() { darwinPlatform.Lock(); darwinPlatform.applied = ""; darwinPlatform.Unlock() })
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

// While PF's own counters stand still the check starts no process. A moved or unreadable counter, a minute gone by and a
// policy found missing each make it read everything again.
func TestDarwinProtectionIntactReadsPFOnlyAfterAChange(t *testing.T) {
	covR3mac03ResetDarwinPlatform(t, t.TempDir(), map[string]bool{}, nil)
	filter := "pfctl -a " + darwinAnchor + " -sr"
	pf := map[string]string{
		filter:          "block drop quick on ! lo0 inet from any to 127.100.0.0/16\n",
		"pfctl -sr":     "scrub-anchor \"com.apple/*\" all\nanchor \"com.apple/*\" all\n",
		"pfctl -s nat":  "rdr-anchor \"com.apple/*\" all\n",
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
