package serve

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

type unreachableLeaseClient struct {
	creates atomic.Int32
	cancel  context.CancelFunc
}

func (c *unreachableLeaseClient) Create(context.Context, tunnellease.LeaseRequest) (tunnellease.Lease, error) {
	if c.creates.Add(1) == 1 {
		time.AfterFunc(100*time.Millisecond, c.cancel) // Ctrl-C during the retry wait
	}
	return tunnellease.Lease{}, &api.APIError{Status: http.StatusConflict, Code: "machine_unreachable", RetryAfter: 2 * time.Second}
}
func (*unreachableLeaseClient) Renew(context.Context, tunnellease.Lease, string) (tunnellease.Lease, error) {
	return tunnellease.Lease{}, nil
}
func (*unreachableLeaseClient) Stop(context.Context, tunnellease.Lease, string) error { return nil }

type unusedCarrier struct{ tunnellease.Carrier }

// StartForeground detaches the session from Ctrl-C, so the create retry wait must still observe it.
func TestStartForegroundCancelDuringCreateRetryReturnsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &unreachableLeaseClient{cancel: cancel}
	_, err := StartForeground(ctx, ForegroundConfig{
		Name: "tunnel", Target: &tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		LeaseClient: client, Carrier: unusedCarrier{}, OwnerMachineID: "machine_cli",
		OwnerSessionID: "session_cli", OwnerSessionKind: tunnellease.OwnerSessionForeground, AccessMode: "public",
	})
	var refused *api.APIError
	if !errors.Is(err, context.Canceled) || errors.As(err, &refused) || client.creates.Load() != 1 {
		t.Fatalf("err=%v creates=%d, want context.Canceled after one create", err, client.creates.Load())
	}
}
