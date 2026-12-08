package connector

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"
)

// A pool holds a primary and a standby carrier to one edge (cloudflared's HA connections). The standby
// dials the other transport first, so one network fault does not end both, and a carrier that dies is
// dialed again at once, not at the next repair tick.
func TestDataCarrierStandbyUsesOtherTransportAndRedialsAtOnce(t *testing.T) {
	config := testDataCarrierConfig()
	poolConfig := DataCarrierPoolConfig{MaximumCarriers: 2, QueueDepth: 4, Preferred: QUIC, Fallback: TCPMux, EdgeID: "edge-a", EdgeProcessEpoch: "epoch-a", FailureDomains: []string{"edge-a", "edge-a/standby"}, Session: testDataCarrierIdentity(), Carrier: config}
	type dialed struct {
		slot      int
		transport Transport
		edge      *DataCarrier
		at        time.Time
	}
	var mu sync.Mutex
	var dials []dialed
	dialer := func(_ context.Context, request DataCarrierDialRequest) (DataCarrierDialResult, error) {
		local, remote := net.Pipe()
		edge, err := NewDataCarrierServer(context.Background(), remote, config, DataCarrierAdmission{Identity: testDataCarrierIdentity(), Authorize: func(context.Context, StreamOpen) error { return nil }})
		if err != nil {
			_ = local.Close()
			_ = remote.Close()
			return DataCarrierDialResult{}, err
		}
		t.Cleanup(func() { _ = edge.Close() })
		mu.Lock()
		dials = append(dials, dialed{request.Slot, request.Transport, edge, time.Now()})
		mu.Unlock()
		return DataCarrierDialResult{Link: local, PeerIdentity: request.Identity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, nil
	}
	pool, err := NewDataCarrierPool(context.Background(), poolConfig, dialer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := pool.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(dials) != 2 || dials[0].slot != 0 || dials[0].transport != QUIC || dials[1].slot != 1 || dials[1].transport != TCPMux {
		mu.Unlock()
		t.Fatalf("dials = %+v, want primary on QUIC and standby on TCP", dials)
	}
	primary := dials[0].edge
	mu.Unlock()
	if got := len(pool.Snapshot()); got != 2 {
		t.Fatalf("pool holds %d carriers, want 2", got)
	}
	killed := time.Now()
	_ = primary.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		count := len(dials)
		var last dialed
		if count > 0 {
			last = dials[count-1]
		}
		mu.Unlock()
		if count >= 3 {
			if last.slot != 0 || last.transport != QUIC {
				t.Fatalf("redial = slot %d %s, want the primary slot on QUIC", last.slot, last.transport)
			}
			if wait := last.at.Sub(killed); wait > 500*time.Millisecond {
				t.Fatalf("lost carrier re-dialed after %v, want at once", wait)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("lost carrier was not re-dialed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
