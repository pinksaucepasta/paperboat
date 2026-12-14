package hostruntimecmd

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
)

// pb doctor --repair restarts the host child of the running build: its file transfers finish first, as before an
// update (DrainForSwap), and a drain that does not finish stops the repair before anything restarts.
func TestPaperboatdRepairDrainsFileTransfersBeforeTheRestart(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.backoffMin = time.Hour
	var mu sync.Mutex
	var ops []string
	refuse := ""
	d.gate = func(_ context.Context, request hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error) {
		if err := request.Validate(); err != nil {
			return hostdproto.UpdateGateResponse{}, err
		}
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, request.Operation)
		if request.Operation == refuse {
			return hostdproto.UpdateGateResponse{}, rootupdate.ErrGateRefused
		}
		return hostdproto.UpdateGateResponse{Target: hostdproto.UpdateGateTargetBinding{Scope: hostdproto.UpdateGateScopeStandalone, MachineID: "machine-1", FailureDomain: hostdproto.UpdateGateScopeStandalone}}, nil
	}
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	platform.clearCalls()
	if err := d.Repair(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ops, ","); got != "target,candidate,drain" {
		t.Fatalf("gate ops before the repair restart = %q", got)
	}

	ops, refuse = nil, hostdproto.UpdateGateDrain
	platform.clearCalls()
	if err := d.Repair(context.Background()); !errors.Is(err, rootupdate.ErrGateRefused) {
		t.Fatalf("a drain that did not finish: %v", err)
	}
	if calls, _, _ := platform.snapshot(); slices.Contains(calls, "prepare") {
		t.Fatalf("the repair restarted over a refused drain: %q", calls)
	}
	if !slices.Contains(ops, hostdproto.UpdateGateRollback) {
		t.Fatalf("a refused drain did not reopen admission: %q", ops)
	}
}
