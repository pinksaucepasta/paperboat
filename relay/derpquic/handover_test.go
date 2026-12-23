package derpquic

import (
	"context"
	"errors"
	"testing"
	"time"

	"tailscale.com/types/key"
)

// A relay that left an account's pool keeps its carriers until the handover deadline (make-before-break), then
// closes them and refuses the account with the non-fatal ErrDraining so clients reconnect through the new relays;
// accounts not listed are untouched and an empty list ends the refusal.
func TestPoolHandoverKeepsCarriersUntilTheDeadlineThenClosesThemNonFatally(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	quic := f.client(address, ca, ga)
	wss, _ := f.wss(s, cb, gb, nil)
	connect(t, quic)
	connectWSS(t, wss)

	deadline := time.Now().Add(400 * time.Millisecond)
	if err := s.SetPoolHandover([]Handover{{AccountID: "account", CloseAt: deadline}}); err != nil {
		t.Fatal(err)
	}
	// Before the deadline the account is served as before, new admissions included.
	if quic.current.conn.Context().Err() != nil {
		t.Fatal("handover closed a carrier before its deadline")
	}
	early := f.client(address, ca, ga)
	connect(t, early)

	eventually(t, func() bool { quic.mu.Lock(); defer quic.mu.Unlock(); return quic.current.conn.Context().Err() != nil })
	eventually(t, func() bool {
		wss.mu.Lock()
		defer wss.mu.Unlock()
		return wss.current != nil && wss.current.ctx.Err() != nil
	})
	if time.Now().Before(deadline) {
		t.Fatal("carriers closed before the handover deadline")
	}
	late := f.client(address, ca, ga)
	var refused *Error
	if err := late.Connect(context.Background()); !errors.Is(err, ErrDraining) || !errors.As(err, &refused) || refused.Fatal() {
		t.Fatalf("admission after the deadline: %v, want the non-fatal ErrDraining", err)
	}

	if err := s.SetPoolHandover([]Handover{{AccountID: "someone-else", CloseAt: time.Now().Add(-time.Second)}}); err != nil {
		t.Fatal(err)
	}
	connect(t, f.client(address, ca, ga))
	if err := s.SetPoolHandover(nil); err != nil {
		t.Fatal(err)
	}
	connect(t, f.client(address, ca, ga))
}

func TestSetPoolHandoverRefusesAnEntryWithoutAnAccount(t *testing.T) {
	f := newFixture(t)
	s, _, _ := f.start("127.0.0.1:0")
	if err := s.SetPoolHandover([]Handover{{AccountID: ""}}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("empty account: %v", err)
	}
}

// A carrier the handover closes is withdrawn from the mesh like every other removal: the other relay must stop
// forwarding to it.
func TestHandoverWithdrawsMeshPresence(t *testing.T) {
	a, b := meshPair(t, true)
	_, kb, _, _ := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	if err := b.server.SetPoolHandover([]Handover{{AccountID: "account", CloseAt: time.Now().Add(-time.Second)}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return a.mesh.holder(kb) == nil })
}

// The deadline timer takes the same path: presence stays until the deadline, then is withdrawn.
func TestHandoverTimerWithdrawsPresence(t *testing.T) {
	a, b := meshPair(t, true)
	_, kb, _, _ := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	deadline := time.Now().Add(500 * time.Millisecond)
	if err := b.server.SetPoolHandover([]Handover{{AccountID: "account", CloseAt: deadline}}); err != nil {
		t.Fatal(err)
	}
	if a.mesh.holder(kb) == nil {
		t.Fatal("presence withdrawn before the handover deadline")
	}
	eventually(t, func() bool { return a.mesh.holder(kb) == nil })
	if time.Now().Before(deadline) {
		t.Fatal("presence withdrawn before the handover deadline")
	}
}

// Maintenance closes every carrier with the non-fatal ErrDraining and admits none, and the same relay serves again after it.
func TestMaintenanceClosesAndReopensTheRelay(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k, c := key.NewNode().Public(), certificate(t)
	g := f.grant(k, c, "a")
	open := f.client(address, c, g)
	connect(t, open)
	s.SetMaintenance(true)
	eventually(t, func() bool { open.mu.Lock(); defer open.mu.Unlock(); return open.current.conn.Context().Err() != nil })
	var refused *Error
	if err := f.client(address, c, g).Connect(context.Background()); !errors.Is(err, ErrDraining) || !errors.As(err, &refused) || refused.Fatal() {
		t.Fatalf("admission during maintenance: %v, want the non-fatal ErrDraining", err)
	}
	if s.Snapshot().Draining || !s.Ready() {
		t.Fatal("maintenance drained the relay")
	}
	s.SetMaintenance(false)
	connect(t, f.client(address, c, g))
}
