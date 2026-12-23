package tunnellease

import (
	"context"
	"testing"
	"time"
)

// accessChangeClient answers renewals with the access mode the temporary tunnel's owner set since.
type accessChangeClient struct {
	*sessionLeaseClient
	mode chan string
}

func (c *accessChangeClient) Renew(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error) {
	renewed, err := c.sessionLeaseClient.Renew(ctx, lease, idempotencyKey)
	select {
	case renewed.AccessMode = <-c.mode:
	default:
	}
	return renewed, err
}

// Who can open a running temporary tunnel may change on the server: the machine learns it at once, keeps serving the same
// temporary tunnel, and what it decides from the mode follows (native private access here, the local proxy's routes).
func TestAChangedAccessModeReachesTheRunningLeaseAtOnce(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	runs := make(chan struct{}, 4)
	carrier := &sessionCarrier{run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		runs <- struct{}{}
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	leases := &accessChangeClient{sessionLeaseClient: &sessionLeaseClient{}, mode: make(chan string, 1)}
	changed := make(chan struct{}, 1)
	manager, err := NewDispatchManager(DispatchManagerConfig{MachineID: "machine_1", Leases: leases, Carriers: &dispatchResolver{carrier: carrier}, Readiness: &dispatchObserver{},
		Owners: dispatchOwners{done: make(chan struct{})}, Now: func() time.Time { return now }, Changed: changed})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	request := testDispatchRequest(t, now)
	if _, err := manager.Dispatch(context.Background(), testDispatchAuthorization(request, now), request); err != nil {
		t.Fatal(err)
	}
	session := manager.sessions()[0]
	readyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := session.WaitReady(readyCtx); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"team", "private", "public"} {
		if session.currentLease().AccessMode == mode {
			continue
		}
		leases.mode <- mode
		changed <- struct{}{}
		for deadline := time.Now().Add(5 * time.Second); session.currentLease().AccessMode != mode; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the running temporary tunnel is still %q, want %q", session.currentLease().AccessMode, mode)
			}
		}
		route := privateAccessRoute{currentLease: session.currentLease}
		if route.private() != (mode == "private") {
			t.Fatalf("local private access with mode %s: %v", mode, route.private())
		}
	}
	if len(runs) != 1 {
		t.Fatalf("the temporary tunnel's carrier ran %d times, want once", len(runs))
	}
}
