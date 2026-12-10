package hostruntimecmd

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 TestWindowsUpdateGateAcceptsParkedHostd, adapted to the one-service model: the
// old awaitWindowsHostdServing gate (deleted with install_windows.go in the p6 rewrite, bcb3b983ee) refused a
// serving hostd with no endpoint and accepted a candidate parked by its owner. The tip's equivalent gate is
// updateReady (paperboatd.go:296): the host child reports ready, or the login user chose offline
// (statedir.OfflineFile, `pb service stop`) and no host child runs at all (paperboatd.go:141 offline,
// paperboatd.go:303 waitHostReady). An owner-stopped machine must confirm its update instead of rolling back
// (update matrix 12-05 S2/S5); a machine that is neither offline nor serving must not pass the gate.
func TestWindowsUpdateGateAcceptsParkedHostd(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{})
	if offline() {
		t.Fatal("the offline flag is present before the test wrote it")
	}
	if d.updateReady(context.Background()) {
		t.Fatal("update gate accepted a machine with no host child and no offline flag")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if d.waitHostReady(ctx) {
		t.Fatal("wait gate accepted a machine with no host child and no offline flag")
	}
	if err := os.WriteFile(statedir.OfflineFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !offline() {
		t.Fatal("owner-stopped flag not seen")
	}
	if !d.updateReady(context.Background()) {
		t.Fatal("update gate refused a parked (owner-stopped) host child")
	}
	if !d.waitHostReady(context.Background()) {
		t.Fatal("wait gate refused a parked (owner-stopped) host child")
	}
}
