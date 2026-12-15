//go:build linux || darwin

package machineguard

import (
	"context"
	"net"
	"strconv"
	"testing"
)

// TestPFAnchorRestoredOnNextApplyAfterExternalFlush pins the macOS PF-anchor
// gap: protection_darwin.go's applyProtection reloads the anchor
// (pfctl -a darwinAnchor -f -), re-adds the rdr hook and re-enables PF, but
// only when it is called. The guard's "apply" operation short-circuits when
// no lease was acquired since the last apply (server.go policyPending), and
// nothing polls pf. So if another program flushes or reloads PF
// (pfctl -F all, pfctl -f /etc/pf.conf, a VPN/firewall app), the rdr rules
// for 127.100.x.y are gone and the daemon's next reconcile ApplyPolicy is a
// no-op: the rules are never put back.
//
// The darwin pfctl runner has no seam (darwinRun is a plain func, see
// covbug_darwin_test.go), so this fakes it at the applyPolicy seam
// (server.go: applyPolicy = applyProtection): the stub standing in for
// `pfctl -a <anchor> -f -` records the anchor as loaded. The test then
// simulates the external flush and requires the next apply -- the daemon's
// per-reconcile ApplyPolicy (coordinator_routes.go) -- to load it again.
// policyIntact stands in for the PF read-back (protectionIntact) that notices
// the flush.
func TestPFAnchorRestoredOnNextApplyAfterExternalFlush(t *testing.T) {
	anchorLoaded := false
	calls := 0
	var loaded []string
	previous := applyPolicy
	applyPolicy = func(_ context.Context, _ Config, leases []*guardedLease) error {
		calls++
		anchorLoaded = true
		loaded = loaded[:0]
		for _, lease := range leases {
			loaded = append(loaded, lease.ip+":"+strconv.Itoa(lease.port))
		}
		return nil
	}
	previousIntact := policyIntact
	policyIntact = func(context.Context, Config, []*guardedLease) (bool, error) { return anchorLoaded, nil }
	t.Cleanup(func() { applyPolicy, policyIntact = previous, previousIntact })

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	g := &guardServer{
		cfg: Config{StateDir: testStateDir(t), LoopbackCIDR: "127.100.0.0/16"},
		leases: map[string]*guardedLease{
			"127.100.1.4:8080": {ip: "127.100.1.4", port: 8080, uid: "501", listener: listener},
		},
		reserved: reservations{Names: map[string]string{}},
	}
	ctx := t.Context()

	// A lease was acquired since the last apply, so the first apply loads
	// the anchor rules for it, as at Serve start / first reconcile.
	g.policyPending = true
	if _, err := g.handle(ctx, nil, "501", request{Operation: "apply"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !anchorLoaded {
		t.Fatalf("precondition: first apply calls=%d anchorLoaded=%v, want 1/true", calls, anchorLoaded)
	}

	// Another program reloads/flushes PF: paperboat's anchor and rdr rules
	// vanish, with no lease change on pb's side.
	anchorLoaded = false

	// The daemon's next reconcile calls ApplyPolicy again; it must restore
	// the flushed anchor rules for the still-held lease.
	if _, err := g.handle(ctx, nil, "501", request{Operation: "apply"}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !anchorLoaded {
		t.Fatalf("BUG: next apply after an external PF flush did not reload the anchor: applyPolicy calls=%d anchorLoaded=%v (want 2/true); server.go handle \"apply\" returns without applying when policyPending is false, and no pf polling/reconcile in the guard restores the flushed rdr rules", calls, anchorLoaded)
	}
	if len(loaded) != 1 || loaded[0] != "127.100.1.4:8080" {
		t.Fatalf("restored anchor serves %v, want [127.100.1.4:8080]", loaded)
	}
}
