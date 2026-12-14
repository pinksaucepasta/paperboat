package rootupdate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

const testDigest = "ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

// fakeGate records the gate operations and refuses the one named in refuse (every one when unreachable).
type fakeGate struct {
	ops         []string
	refuse      string
	unreachable bool
}

func (g *fakeGate) call(ctx context.Context, request hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error) {
	if err := request.Validate(); err != nil {
		return hostdproto.UpdateGateResponse{}, err
	}
	if ctx.Err() != nil {
		return hostdproto.UpdateGateResponse{}, ctx.Err() // a request on an ended context never reaches the host
	}
	g.ops = append(g.ops, request.Operation)
	if g.unreachable {
		return hostdproto.UpdateGateResponse{}, errors.New("dial: no such file")
	}
	if request.Operation == g.refuse {
		return hostdproto.UpdateGateResponse{}, ErrGateRefused
	}
	return hostdproto.UpdateGateResponse{Target: hostdproto.UpdateGateTargetBinding{Scope: hostdproto.UpdateGateScopeStandalone, MachineID: "machine-1", FailureDomain: hostdproto.UpdateGateScopeStandalone}}, nil
}

// A swap first drains the running version's file transfers through the worker's gate (old prepareInstallMaintenance,
// 5de27f71b6 install_unix.go:341, and the canary probe of old workerupdate Candidate): every request is valid for the
// gate, a refused probe or drain stops the swap and reopens admission, and no answering host child means nothing to drain.
func TestDrainForSwapFencesTransfersBeforeTheSwap(t *testing.T) {
	gate := &fakeGate{}
	if _, err := DrainForSwap(context.Background(), gate.call, oldVersion, newVersion, testDigest); err != nil || strings.Join(gate.ops, ",") != "target,candidate,drain" {
		t.Fatalf("drain: %v, ops %v", err, gate.ops)
	}
	gate = &fakeGate{refuse: hostdproto.UpdateGateDrain}
	if _, err := DrainForSwap(context.Background(), gate.call, oldVersion, newVersion, testDigest); !errors.Is(err, ErrGateRefused) || strings.Join(gate.ops, ",") != "target,candidate,drain,rollback" {
		t.Fatalf("a refused drain: %v, ops %v", err, gate.ops)
	}
	gate = &fakeGate{refuse: hostdproto.UpdateGateCandidate}
	if _, err := DrainForSwap(context.Background(), gate.call, oldVersion, newVersion, testDigest); !errors.Is(err, ErrGateRefused) || !strings.Contains(err.Error(), "health probe") {
		t.Fatalf("a failed health probe: %v", err)
	}
	gate = &fakeGate{refuse: hostdproto.UpdateGateTarget}
	if _, err := DrainForSwap(context.Background(), gate.call, oldVersion, newVersion, testDigest); !errors.Is(err, ErrGateRefused) {
		t.Fatalf("a refused target must stop the swap, not count as no host: %v", err)
	}
	gate = &fakeGate{unreachable: true}
	if _, err := DrainForSwap(context.Background(), gate.call, oldVersion, newVersion, testDigest); err != nil {
		t.Fatalf("no host child: %v", err)
	}
	gate = &fakeGate{} // a reinstall or repair of the running version restarts the host child too
	if _, err := DrainForSwap(context.Background(), gate.call, newVersion, newVersion, testDigest); err != nil || strings.Join(gate.ops, ",") != "target,candidate,drain" {
		t.Fatalf("the same version was not drained: %v, ops %v", err, gate.ops)
	}
	gate = &fakeGate{}
	abort, err := DrainForSwap(context.Background(), gate.call, oldVersion, newVersion, testDigest)
	if err != nil {
		t.Fatal(err)
	}
	abort()
	if strings.Join(gate.ops, ",") != "target,candidate,drain,rollback" {
		t.Fatalf("abort did not reopen admission: %v", gate.ops)
	}
	// A cancelled update still reopens admission: abort's request does not inherit the ended context.
	gate = &fakeGate{}
	ctx, cancel := context.WithCancel(context.Background())
	abort, err = DrainForSwap(ctx, gate.call, oldVersion, newVersion, testDigest)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	abort()
	if strings.Join(gate.ops, ",") != "target,candidate,drain,rollback" {
		t.Fatalf("abort after cancellation: %v", gate.ops)
	}
}

// pb update drains before it touches the installed binary; a drain that does not finish leaves the binary as it was.
func TestUpdateDrainsTransfersBeforeReplacingTheBinary(t *testing.T) {
	h := setup(t, oldVersion)
	gate := &fakeGate{refuse: hostdproto.UpdateGateDrain}
	h.deps.Gate = gate.call
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrGateRefused) {
		t.Fatalf("a refused drain: %v", err)
	}
	if got := h.read(h.binary); got != "old binary" || exists(updatePath(pendingName)) {
		t.Fatalf("the binary changed under a refused drain: %q", got)
	}
	gate = &fakeGate{}
	h.deps.Gate = gate.call
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	if got := h.read(h.binary); got != "new binary bytes" || strings.Join(gate.ops, ",") != "target,candidate,drain" {
		t.Fatalf("binary %q, ops %v", got, gate.ops)
	}
}
