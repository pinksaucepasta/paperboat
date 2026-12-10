package updated

import (
	"context"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// controlMutex serializes control operations (install, automatic updates). A background pass only borrows it: Lock
// cancels a pass in progress, which stops at its next call and retries on the next tick.
type controlMutex struct {
	sync.Mutex
	pass    sync.Mutex
	waiting int
	yield   context.CancelFunc
}

func (m *controlMutex) Lock() {
	m.pass.Lock()
	m.waiting++
	if m.yield != nil {
		m.yield()
	}
	m.pass.Unlock()
	m.Mutex.Lock()
	m.pass.Lock()
	m.waiting--
	m.pass.Unlock()
}

// borrow takes the lock for a background pass unless a control request is
// waiting for it. Release with returnBorrowed.
func (m *controlMutex) borrow(ctx context.Context) (context.Context, bool) {
	if !m.TryLock() {
		return nil, false
	}
	m.pass.Lock()
	defer m.pass.Unlock()
	if m.waiting != 0 {
		m.Unlock()
		return nil, false
	}
	ctx, m.yield = context.WithCancel(ctx)
	return ctx, true
}

func (m *controlMutex) returnBorrowed() {
	m.pass.Lock()
	m.yield()
	m.yield = nil
	m.pass.Unlock()
	m.Unlock()
}

// startCarrierReconcile starts the updater-owned carrier poller. Carrier reconciliation owns its native activation
// lock, not the control mutex: draining a hostd operation must not block a control request.
func startCarrierReconcile(ctx context.Context, reconcileCarrier func(context.Context) error) func() {
	if ctx == nil || reconcileCarrier == nil {
		return func() {}
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(done)
		ticker := time.NewTicker(carrierReconcileInterval)
		defer ticker.Stop()
		reconcile := func() {
			if workerCtx.Err() != nil {
				return
			}
			passCtx, finish := context.WithTimeout(workerCtx, 2*time.Minute)
			err := reconcileCarrier(passCtx)
			finish()
			if err != nil && workerCtx.Err() == nil {
				if reporter := errorreport.Current(); reporter != nil {
					reporter.ObserveFailure(workerCtx, "paperboatd", "service", "reconciliation", "service_failed", err)
				}
			}
		}
		reconcile()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-ticker.C:
				reconcile()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
