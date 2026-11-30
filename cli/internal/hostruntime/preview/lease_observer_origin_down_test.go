package preview

import (
	"context"
	"testing"
	"time"
)

// hang-r2 2026-11-30: the owner reports the origin down right after readiness, so the server
// projects state origin_unavailable with allocation, edge and endpoint ready. The observer waited
// for state ready and the CLI hung until the readiness timeout with no message.
func TestLeaseObserverPublishesLeaseWhoseAppIsNotAnswering(t *testing.T) {
	now := time.Now().UTC()
	lease := Lease{
		Schema: PreviewTunnelSchemaV1, Kind: PreviewLeaseKind, ID: "preview_observer_down", AccountID: "account_01", ActorID: "actor_01",
		OwnerMachineID: "host_01", OwnerSessionID: "owner_session_01", OwnerSessionKind: "foreground", Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:18732"}, AccessMode: "public",
		Endpoint: "https://ready-otter.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour),
		State: "origin_unavailable", AllocationState: "ready", EdgeState: "ready", OriginState: "unavailable",
		CreatedAt: now.Add(-time.Minute), LastRenewedAt: now, CreateOperationID: "operation_observer_down", ETag: formatLeaseETag("preview_observer_down", 5), Generation: 5,
	}
	carrier, err := NewLeaseObserverCarrier(LeaseObserverCarrierConfig{PollInterval: time.Millisecond, Reader: leaseReaderFunc(func(context.Context, string) (Lease, error) {
		return lease, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan Lease, 1)
	go func() { _ = carrier.Run(ctx, lease, func(observed Lease) error { ready <- observed; return nil }) }()
	select {
	case observed := <-ready:
		if observed.State != "origin_unavailable" || observed.Endpoint != lease.Endpoint {
			t.Fatalf("published lease = %+v", observed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a ready URL whose app is not answering was never published")
	}
}
