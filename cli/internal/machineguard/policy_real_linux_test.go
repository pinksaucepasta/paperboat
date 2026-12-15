//go:build linux

package machineguard

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// On the real kernel: the guard notices its nft table deleted (`nft flush ruleset`, a restart of nftables.service)
// or emptied (`nft flush table`), and puts it back within its check bound with no daemon apply. CircleCI's root pass
// (tools/cli-root-tests.sh) runs it.
func TestRealNftPolicyRestoredAfterAnotherProgramRemovesIt(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil || os.Geteuid() != 0 {
		t.Skip("needs nft and root")
	}
	// Its own table, denying only its own address: other packages' tests run in parallel and may hold the guard's.
	previousTable, previousPrefixes, previous := guardTable, nftPrefixes, nftApplied.Load()
	guardTable, nftPrefixes = "paperboat_watch_test", func() []string { return []string{"127.100.253.80/32"} }
	nftApplied.Store(nil)
	if exec.Command("nft", "list", "table", "inet", guardTable).Run() == nil {
		t.Fatal("the test table is already installed")
	}
	t.Cleanup(func() {
		_ = exec.Command("nft", "delete", "table", "inet", guardTable).Run()
		guardTable, nftPrefixes = previousTable, previousPrefixes
		nftApplied.Store(previous)
	})
	g := realPolicyGuard(t, t.TempDir(), &guardedLease{ip: "127.100.253.80", port: 47080, uid: "0"})
	for _, wipe := range [][]string{{"delete", "table", "inet", guardTable}, {"flush", "table", "inet", guardTable}} {
		if output, err := exec.Command("nft", wipe...).CombinedOutput(); err != nil {
			t.Fatalf("nft %v: %v: %s", wipe, err, output)
		}
		took := awaitRestore(t, g, func() bool {
			out, err := exec.Command("nft", "list", "table", "inet", guardTable).Output()
			// the lease's accept and the range's reject (the fail-closed rules) are back in the kernel
			return err == nil && strings.Contains(string(out), "127.100.253.80") && strings.Contains(string(out), "reject")
		})
		t.Logf("nft %v restored in %v", wipe, took)
	}
}
