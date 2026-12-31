package hostruntimecmd

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// updateReady passes when the host child reports ready, or the login user chose offline
// (`pb daemon stop`) and no host child runs: a stopped machine confirms its update instead of rolling
// back.
func TestWindowsUpdateGateAcceptsParkedHostd(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{})
	if offline() {
		t.Fatal("the offline flag is present before the test wrote it")
	}
	if d.updateReady(context.Background()) {
		t.Fatal("update gate accepted a machine with no host child and no offline flag")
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
}
