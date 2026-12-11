//go:build darwin

package machineguard

import (
	"context"
	"net"
	"testing"
)

// An ordinary stop (paperboatd's ctx ended, so the guard is handing over) keeps no lease on macOS, which has no
// descriptor store, and reapplies the rules with none before the sockets close: applyProtection then retires every
// machine alias with its PF states (darwinRetireLocked(all): pfctl -k per address, or the whole range past a batch),
// so open connections to the machine addresses end when pb stops. RunInProcess's FailClosed follows on the same path.
func TestDarwinOrdinaryStopReappliesRulesWithoutLeases(t *testing.T) {
	var applied [][]*guardedLease
	previous := applyPolicy
	t.Cleanup(func() { applyPolicy = previous })
	applyPolicy = func(_ context.Context, _ Config, leases []*guardedLease) error {
		applied = append(applied, leases)
		return nil
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	lease := &guardedLease{hostname: "machine", ip: "127.100.0.5", port: 22, listener: listener}
	g := &guardServer{
		leases: map[string]*guardedLease{"machine": lease}, names: map[controlConn]map[string]string{},
		connections: map[controlConn]string{}, handingOver: true,
	}
	if err := g.closeOwned(); err != nil {
		t.Fatal(err)
	}
	if len(g.leases) != 0 {
		t.Fatalf("an ordinary stop kept %d leases on macOS", len(g.leases))
	}
	if len(applied) != 1 || len(applied[0]) != 0 {
		t.Fatalf("rules applied %d times with %v, want once with no lease (the state-killing retirement)", len(applied), applied)
	}
	if conn, err := net.Dial("tcp4", listener.Addr().String()); err == nil {
		conn.Close()
		t.Fatal("the lease's socket still accepts after the stop")
	}
}
