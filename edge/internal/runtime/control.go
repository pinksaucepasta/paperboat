package runtime

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

type ControlDependency struct {
	Reporter    *reporting.Reporter
	Source      control.RouteSource
	TrustSource control.TrustSource
	ApplyTrust  func([]byte) error // revocations
	ApplyJWKS   func([]byte) error
	NodeID      string
	Interval    time.Duration

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	lastErr error
}

func (c *ControlDependency) Start(ctx context.Context) error {
	if c.Source == nil || c.TrustSource == nil || c.ApplyTrust == nil || c.ApplyJWKS == nil || c.NodeID == "" || c.Interval <= 0 {
		return ErrWorkerInvalid
	}
	if _, err := c.Source.DesiredRoutes(ctx, c.NodeID); err != nil {
		return err
	}
	if err := c.refresh(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	workerCtx, cancel := context.WithCancel(ctx)
	c.cancel, c.done = cancel, make(chan struct{})
	done := c.done
	c.mu.Unlock()
	go func() {
		defer safego.Report()
		defer close(done)
		ticker := time.NewTicker(c.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-ticker.C:
				c.recordError(workerCtx, c.refresh(workerCtx))
			}
		}
	}()
	return nil
}

func (c *ControlDependency) refresh(ctx context.Context) error {
	document, err := c.TrustSource.Revocations(ctx)
	if err != nil {
		return err
	}
	if err := c.ApplyTrust(document); err != nil {
		return err
	}
	keys, err := c.TrustSource.JWKS(ctx)
	if err != nil {
		return err
	}
	return c.ApplyJWKS(keys)
}

func (c *ControlDependency) recordError(ctx context.Context, err error) {
	c.mu.Lock()
	c.lastErr = err
	c.mu.Unlock()
	observeWorkerFailure(ctx, c.Reporter, "control_trust", err)
}
func (c *ControlDependency) LastError() error { c.mu.Lock(); defer c.mu.Unlock(); return c.lastErr }

func (c *ControlDependency) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel, c.done = nil, nil
	c.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return errors.Join(ErrWorkerInvalid, ctx.Err())
	}
}

var _ Component = (*ControlDependency)(nil)
