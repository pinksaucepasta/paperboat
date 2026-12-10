//go:build linux

package machineguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// After a boot the kernel has no guard table: FailClosed (paperboatd's first step, before any login, sshd or child)
// loads the deny-only table. After a restart the stopped guard's table, leases included, stays untouched.
func TestFailClosedRestoresTheDenyTableOnlyAfterBoot(t *testing.T) {
	for _, test := range []struct {
		name       string
		tableThere bool
		wantLoad   bool
	}{{"boot", false, true}, {"restart", true, false}} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			capture, calls := filepath.Join(dir, "rules"), filepath.Join(dir, "calls")
			listExit := "1"
			if test.tableThere {
				listExit = "0"
			}
			script := "#!/bin/sh\necho \"$*\" >> \"$CALLS\"\nif [ \"$1\" = list ]; then exit " + listExit + "; fi\n" +
				"if [ \"$1\" = \"-f\" ]; then cat > \"$CAPTURE\"; fi\nexit 0\n"
			if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CAPTURE", capture)
			t.Setenv("CALLS", calls)
			if err := FailClosed(t.Context()); err != nil {
				t.Fatal(err)
			}
			rules, err := os.ReadFile(capture)
			if loaded := err == nil; loaded != test.wantLoad {
				log, _ := os.ReadFile(calls)
				t.Fatalf("rules loaded = %v, want %v; nft calls:\n%s", loaded, test.wantLoad, log)
			}
			if test.wantLoad && (!strings.Contains(string(rules), "ip daddr 127.100.0.0/16 reject") || strings.Contains(string(rules), "skuid")) {
				t.Fatalf("boot rules are not deny-only:\n%s", rules)
			}
		})
	}
}
