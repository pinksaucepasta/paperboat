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
	t.Cleanup(func() { darwinRun, darwinValidate = previous, previousValidate })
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

// The check only reads PF: a changed anchor, a root ruleset that no longer reaches it, translation rules that skip
// its rdr rules, or PF disabled each report the policy missing, and none of them loads, enables or flushes anything.
func TestDarwinProtectionIntactReadsWithoutReloading(t *testing.T) {
	covR3mac03ResetDarwinPlatform(t, t.TempDir(), map[string]bool{}, nil)
	anchorFilter := "pfctl -a " + darwinAnchor + " -sr"
	anchorNat := "pfctl -a " + darwinAnchor + " -s nat"
	good := func() map[string]string {
		return map[string]string{
			anchorFilter:    "block drop quick on ! lo0 inet from any to 127.100.0.0/16\n",
			anchorNat:       "",
			"pfctl -sr":     "scrub-anchor \"com.apple/*\" all fragment reassemble\nanchor \"com.apple/*\" all\n",
			"pfctl -s nat":  "nat-anchor \"com.apple/*\" all\nrdr-anchor \"com.apple/*\" all\n",
			"pfctl -s info": "Status: Enabled for 0 days 00:01:00\n",
		}
	}
	// darwinValidate stands in for darwinValidatePolicy (pfpolicy_test.go covers its parsing): the fake reports what
	// it reports for the root rules and lo0's skip flag. reads is how many PF reads the check makes before it stops at the removal: it reads in a fixed order and stops
	// at the first missing piece, so each case proves its own read noticed it.
	cases := map[string]struct {
		change func(map[string]string)
		reads  int
	}{
		"anchor flushed":        {func(pf map[string]string) { pf[anchorFilter] = "" }, 2},
		"root reloaded":         {func(pf map[string]string) { pf["pfctl -sr"] = "scrub-anchor \"com.apple/*\" all fragment reassemble\n" }, 3},
		"lo0 skipped":           {func(pf map[string]string) { pf["pfctl -s Interfaces"] = "lo0 (skip)" }, 3},
		"translation reloaded":  {func(pf map[string]string) { pf["pfctl -s nat"] = "nat-anchor \"com.apple/*\" all\n" }, 4},
		"pf disabled":           {func(pf map[string]string) { pf["pfctl -s info"] = "Status: Disabled\n" }, 5},
		"machine alias removed": {func(map[string]string) {}, 5},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			pf := good()
			calls := fakeDarwinRun(t, pf)
			applied, err := darwinAnchorRules(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			darwinPlatform.Lock()
			darwinPlatform.applied = applied
			darwinPlatform.Unlock()
			t.Cleanup(func() { darwinPlatform.Lock(); darwinPlatform.applied = ""; darwinPlatform.Unlock() })
			c.change(pf)
			*calls = nil
			// 127.100.253.71 is not on lo0: with every PF read intact, the missing alias alone reports it.
			intact, err := protectionIntact(context.Background(), Config{}, []*guardedLease{{ip: "127.100.253.71", port: 8080}})
			if intact { // a read error (the lo0 skip refusal) also reports it missing
				t.Fatalf("intact=%v err=%v, want the removal noticed", intact, err)
			}
			if len(*calls) != c.reads {
				t.Fatalf("the check stopped after %d reads %q, want %d", len(*calls), *calls, c.reads)
			}
			for _, call := range *calls {
				if fields := strings.Fields(call); slices.ContainsFunc(fields, func(f string) bool { return f == "-f" || f == "-E" || f == "-F" || f == "-R" || f == "-N" }) || fields[0] == "ifconfig" {
					t.Fatalf("the check changed PF or lo0: %q", call)
				}
			}
		})
	}
}
