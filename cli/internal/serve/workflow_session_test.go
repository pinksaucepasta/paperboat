package serve

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

type composedLeaseClient struct{ create tunnellease.LeaseRequest }

func (c *composedLeaseClient) Create(_ context.Context, request tunnellease.LeaseRequest) (tunnellease.Lease, error) {
	c.create = request
	now := time.Now().UTC()
	return tunnellease.Lease{
		ID: "prv_1", AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: request.OwnerMachineID, OwnerSessionID: request.OwnerSessionID, OwnerSessionKind: request.OwnerSessionKind,
		Target: request.Target, AccessMode: "public", Endpoint: "https://quiet.tunnel.test", EndpointState: "ready",
		LeaseDeadline: now.Add(time.Hour), State: "ready", CreatedAt: now, LastRenewedAt: now,
		Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzE:1"`,
	}, nil
}

func (*composedLeaseClient) Stop(context.Context, tunnellease.Lease, string) error { return nil }

type composedCarrier struct {
	silent bool
	closes atomic.Int32
}

func (c *composedCarrier) Run(ctx context.Context, lease tunnellease.Lease, ready func(tunnellease.Lease) error) error {
	if !c.silent {
		if err := ready(lease); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (c *composedCarrier) Close(context.Context) error {
	c.closes.Add(1)
	return nil
}

func targetConfig(client *composedLeaseClient, carrier tunnellease.Carrier) ForegroundConfig {
	return ForegroundConfig{
		Name: "tunnel", Target: &tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1",
		OwnerSessionKind: tunnellease.OwnerSessionForeground, ReadyTimeout: 10 * time.Second, DrainTimeout: 10 * time.Second,
	}
}

func TestForegroundPublishesTheReadyLeaseAndClosesTheCarrier(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, carrier := &composedLeaseClient{}, &composedCarrier{}
	foreground, err := StartForeground(ctx, targetConfig(client, carrier))
	if err != nil {
		t.Fatal(err)
	}
	if client.create.Target.Scheme != "http" || client.create.Target.Address != "127.0.0.1:3000" {
		t.Fatalf("created target=%#v", client.create.Target)
	}
	if foreground.Lease.ID != "prv_1" || foreground.Lease.Endpoint != "https://quiet.tunnel.test" || foreground.Lease.State != "ready" {
		t.Fatalf("foreground lease=%#v", foreground.Lease)
	}
	cancel()
	if err := foreground.Wait(); err != nil {
		t.Fatal(err)
	}
	if carrier.closes.Load() == 0 {
		t.Fatal("the carrier was not closed")
	}
}

func TestForegroundWaitGivesEveryWaiterTheMixedParentCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	foreground, err := StartForeground(ctx, targetConfig(&composedLeaseClient{}, &composedCarrier{}))
	if err != nil {
		t.Fatal(err)
	}
	parentCause := errors.New("temporary tunnel parent stopped after an I/O failure")
	cancel(errors.Join(context.Canceled, parentCause))
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- foreground.Wait() }()
	}
	for range 2 {
		if err := <-results; !errors.Is(err, context.Canceled) || !errors.Is(err, parentCause) {
			t.Fatalf("Wait error lost the mixed parent cause: %v", err)
		}
	}
}

func TestForegroundReadinessTimeoutClosesTheCarrier(t *testing.T) {
	carrier := &composedCarrier{silent: true}
	config := targetConfig(&composedLeaseClient{}, carrier)
	config.ReadyTimeout = 100 * time.Millisecond
	if _, err := StartForeground(context.Background(), config); !errors.Is(err, ErrLeaseReadinessTimeout) {
		t.Fatalf("readiness error = %v", err)
	}
	if carrier.closes.Load() == 0 {
		t.Fatal("the carrier was not closed")
	}
}

func TestForegroundNeedsATarget(t *testing.T) {
	config := targetConfig(&composedLeaseClient{}, &composedCarrier{})
	config.Target = nil
	if _, err := StartForeground(context.Background(), config); !errors.Is(err, ErrInvalidSource) {
		t.Fatalf("without a target: %v", err)
	}
}
