//go:build linux

package machineguard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeNft puts an nft on PATH that keeps one table in a file: "-f -" stores the script, "list table" prints it (and
// fails while a file named listfail is next to the table), and every call is logged.
func fakeNft(t *testing.T) (table, log string) {
	t.Helper()
	dir := t.TempDir()
	table, log = filepath.Join(dir, "table"), filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n" +
		"if [ \"$1\" = -f ]; then cat > '" + table + "'; exit 0; fi\n" +
		"if [ \"$1\" = list ] && [ -f '" + table + "' ] && [ ! -f '" + dir + "/listfail' ]; then cat '" + table + "'; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := nftApplied.Load()
	nftApplied.Store(nil) // no earlier test's read-back
	t.Cleanup(func() { nftApplied.Store(previous) })
	return table, log
}

// The check compares the owned table with what the last apply installed, in one read: `nft flush ruleset` (a
// restart of Debian's nftables.service) or an edit of the table reports it missing, and the check never loads one.
func TestNftProtectionIntactComparesTheAppliedTable(t *testing.T) {
	table, log := fakeNft(t)
	ctx := context.Background()
	if intact, err := protectionIntact(ctx, Config{}, nil); err != nil || intact {
		t.Fatalf("before any apply: intact=%v err=%v, want missing", intact, err)
	}
	if err := applyProtection(ctx, Config{}, nil); err != nil {
		t.Fatal(err)
	}
	loads := func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "-f -")
	}
	before := loads()
	if intact, err := protectionIntact(ctx, Config{}, nil); err != nil || !intact {
		t.Fatalf("after apply: intact=%v err=%v, want intact", intact, err)
	}
	if err := os.Remove(table); err != nil { // nft flush ruleset
		t.Fatal(err)
	}
	if intact, _ := protectionIntact(ctx, Config{}, nil); intact {
		t.Fatal("a flushed table reported intact")
	}
	if err := applyProtection(ctx, Config{}, nil); err != nil {
		t.Fatal(err)
	}
	before++
	file, err := os.OpenFile(table, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	file.WriteString("chain extra { }\n")
	file.Close()
	if intact, _ := protectionIntact(ctx, Config{}, nil); intact {
		t.Fatal("a changed table reported intact")
	}
	if got := loads(); got != before {
		t.Fatalf("the check loaded rules: %d loads, want %d", got, before)
	}
}

// A read-back that fails after `nft -f` loaded the table is no apply failure (the rules are in the kernel, and in a
// container a failed first apply would switch to unmarked direct binds): the check then has nothing to compare and
// reports the policy missing, so the next check reloads.
func TestNftApplySucceedsWhenTheReadBackFails(t *testing.T) {
	table, _ := fakeNft(t)
	listFail := filepath.Join(filepath.Dir(table), "listfail")
	if err := os.WriteFile(listFail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := applyProtection(ctx, Config{}, nil); err != nil {
		t.Fatalf("apply with a failing read-back = %v, want nil", err)
	}
	if _, err := os.Stat(table); err != nil {
		t.Fatalf("the rules were not loaded: %v", err)
	}
	if intact, err := protectionIntact(ctx, Config{}, nil); err != nil || intact {
		t.Fatalf("after an apply without read-back: intact=%v err=%v, want missing", intact, err)
	}
	if err := os.Remove(listFail); err != nil {
		t.Fatal(err)
	}
	if err := applyProtection(ctx, Config{}, nil); err != nil {
		t.Fatal(err)
	}
	if intact, err := protectionIntact(ctx, Config{}, nil); err != nil || !intact {
		t.Fatalf("after the reload: intact=%v err=%v, want intact", intact, err)
	}
}
