//go:build linux

package machineguard

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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
	previous, previousVerified, previousGeneration := nftApplied.Load(), nftVerified.Load(), nftGeneration
	nftApplied.Store(nil) // no earlier test's read-back
	nftVerified.Store(nil)
	nftGeneration = func() (uint32, error) { return 0, errors.New("no kernel table behind the fake nft") }
	t.Cleanup(func() {
		nftApplied.Store(previous)
		nftVerified.Store(previousVerified)
		nftGeneration = previousGeneration
	})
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

// An idle machine's check starts no nft while the kernel's change counter stands still, and compares the table again as
// soon as it moves: another program's flush is found at the next check, as before.
func TestNftProtectionIntactStartsNftOnlyAfterAChange(t *testing.T) {
	table, log := fakeNft(t)
	generation := uint32(7)
	nftGeneration = func() (uint32, error) { return generation, nil }
	ctx := context.Background()
	if err := applyProtection(ctx, Config{}, nil); err != nil {
		t.Fatal(err)
	}
	calls := func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "\n")
	}
	check := func(want bool) {
		t.Helper()
		if intact, err := protectionIntact(ctx, Config{}, nil); intact != want {
			t.Fatalf("intact=%v err=%v, want %v", intact, err, want)
		}
	}
	check(true)
	before := calls()
	for range 10 {
		check(true)
	}
	if got := calls(); got != before {
		t.Fatalf("ten checks of an unchanged table started nft %d times, want 0", got-before)
	}
	generation++ // an unrelated table changed
	check(true)
	if got := calls(); got != before+1 {
		t.Fatalf("a check after a change started nft %d times, want 1", got-before)
	}
	if err := os.Remove(table); err != nil { // nft flush ruleset
		t.Fatal(err)
	}
	generation++
	check(false)
	check(false) // a failed comparison is never remembered as intact
}

func TestParseNftGeneration(t *testing.T) {
	message := make([]byte, unix.NLMSG_HDRLEN+4+8)
	binary.NativeEndian.PutUint16(message[4:], unix.NFNL_SUBSYS_NFTABLES<<8|unix.NFT_MSG_NEWGEN)
	binary.NativeEndian.PutUint16(message[20:], 8)
	binary.NativeEndian.PutUint16(message[22:], unix.NFTA_GEN_ID)
	binary.BigEndian.PutUint32(message[24:], 4242)
	if got, err := parseNftGeneration(message); err != nil || got != 4242 {
		t.Fatalf("generation = %d, %v, want 4242", got, err)
	}
	for size := range len(message) {
		if _, err := parseNftGeneration(message[:size]); err == nil {
			t.Fatalf("a message cut to %d bytes was accepted", size)
		}
	}
	binary.NativeEndian.PutUint16(message[4:], unix.NLMSG_ERROR)
	if _, err := parseNftGeneration(message); err == nil {
		t.Fatal("a refusal was read as a generation")
	}
}
