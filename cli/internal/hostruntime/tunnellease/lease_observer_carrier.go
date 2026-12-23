package tunnellease

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrLeaseObserverInvalid        = errors.New("invalid tunnel lease observer")
	ErrLeaseObserverClosed         = errors.New("tunnel lease observer is closed")
	ErrLeaseObserverReaderRequired = errors.New("tunnel lease observer requires a read client")
	ErrLeaseObserverBinding        = errors.New("tunnel lease observer received a different lease")
	ErrLeaseObserverTerminal       = errors.New("tunnel lease reached a terminal state before readiness")
)

const (
	defaultLeaseObserverPoll = 250 * time.Millisecond
	maxLeaseObserverPoll     = 5 * time.Second
	// leaseObserverPendingCap bounds the backoff of the readiness poll: a temporary tunnel that stays pending
	// is read every 2 s, not every 250 ms.
	leaseObserverPendingCap = 2 * time.Second
	// leaseObserverQuickReads is how many readiness reads keep the configured interval before backing off.
	leaseObserverQuickReads = 8
	// leaseObserverIdleRefresh bounds re-reads of a ready lease when no change wait is available or it
	// fails; while the wait works the hub's one-minute fallback applies.
	leaseObserverIdleRefresh = 30 * time.Second
)

// LeaseChangeWaiter is an optional LeaseReader extension: one long-held request on the owner machine's
// event topics (POST /v1/machines/{id}/events/wait). A ready lease is re-read only when its temporary tunnels
// topic moves, instead of on every poll tick.
type LeaseChangeWaiter interface {
	WaitMachineEvents(ctx context.Context, machineID string, known map[string]int64) (map[string]int64, error)
}

// LeaseReader is the read-only half of the temporary tunnel control-plane client. It
// is deliberately separate from LeaseClient so a CLI can use its ordinary
// client-session bearer for reads while machine proofs are used for mutations.
type LeaseReader interface {
	Get(context.Context, string) (Lease, error)
}

// LeaseObserverCarrier is the production CLI carrier. It never opens a data
// connection: stable hostd receives the server dispatch and owns the one
// authenticated machine carrier. This object only observes the server lease
// until hostd has reported allocation, edge, and origin readiness.
type LeaseObserverCarrier struct {
	mu       sync.Mutex
	reader   LeaseReader
	auth     api.MachineAuthSource
	poll     time.Duration
	closed   bool
	cancel   context.CancelFunc
	done     chan struct{}
	closeErr error
	observed Lease
}

type LeaseObserverCarrierConfig struct {
	Reader       LeaseReader
	MachineAuth  api.MachineAuthSource
	PollInterval time.Duration
}

func NewLeaseObserverCarrier(config LeaseObserverCarrierConfig) (*LeaseObserverCarrier, error) {
	if config.PollInterval == 0 {
		config.PollInterval = defaultLeaseObserverPoll
	}
	if config.PollInterval <= 0 || config.PollInterval > maxLeaseObserverPoll {
		return nil, ErrLeaseObserverInvalid
	}
	return &LeaseObserverCarrier{reader: config.Reader, auth: config.MachineAuth, poll: config.PollInterval}, nil
}

// SetLeaseReader completes composition after the API client is constructed.
// It is valid only before Run, which prevents a foreground session from
// changing the resource it is observing underneath an active readiness wait.
func (c *LeaseObserverCarrier) SetLeaseReader(reader LeaseReader) error {
	if c == nil || reader == nil {
		return ErrLeaseObserverReaderRequired
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrLeaseObserverClosed
	}
	if c.done != nil {
		return ErrLeaseObserverInvalid
	}
	c.reader = reader
	return nil
}

// CheckOrigin uses the same connection and TLS policy as the host carrier, except that an https app on localhost
// or an IP literal is only connected to: its TLS policy is the temporary tunnel's public name, which does not exist yet, and
// an app that picks its site by SNI refuses a nameless handshake ("Nothing answers" for a running app).
// The CLI calls it only after acquiring an authenticated local owner lease,
// before publishing a temporary tunnel. It does not replace host/edge readiness.
func (c *LeaseObserverCarrier) CheckOrigin(ctx context.Context, target LeaseTarget) error {
	probeCtx, cancel := context.WithTimeout(ctx, defaultDataCarrierLeaseDialTimeout)
	defer cancel()
	if strings.EqualFold(strings.TrimSpace(target.Scheme), "https") && target.PublicHost == "" && connectorprotocol.OriginHostIsLocalhostOrIP(target.Address) {
		target.Scheme = "tcp"
	}
	connection, err := dialLeaseOrigin(probeCtx, target)
	if err != nil {
		return err
	}
	return connection.Close()
}

// ReadinessDetail returns only dimensions from a validated owner-bound read.
func (c *LeaseObserverCarrier) ReadinessDetail() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.observed.ID == "" {
		return "No readiness response was received; check `pb doctor` and retry."
	}
	return fmt.Sprintf("Last readiness: allocation %s, edge %s, origin %s. Check `pb doctor` and retry.", c.observed.AllocationState, c.observed.EdgeState, c.observed.OriginState)
}

// MachineAuthSource exposes the renewable machine identity used for create,
// renew, and stop mutations. Read requests still use the client bearer.
func (c *LeaseObserverCarrier) MachineAuthSource() (api.MachineAuthSource, error) {
	if c == nil {
		return nil, ErrLeaseObserverInvalid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrLeaseObserverClosed
	}
	if c.auth == nil {
		return nil, ErrLeaseObserverInvalid
	}
	return c.auth, nil
}

// NeedsOwnerSessionLease marks the hostd-backed production carrier. The CLI
// must acquire a host-owned local lifetime before it asks the control plane
// to create the temporary tunnel; injected carriers used by tests may omit this seam.
func (c *LeaseObserverCarrier) NeedsOwnerSessionLease() bool { return c != nil }

// LeaseLifecycleOwnership makes stable hostd the sole authority for renew and
// stop. The CLI continues to observe state and owns only its local owner lease.
func (c *LeaseObserverCarrier) LeaseLifecycleOwnership() LeaseLifecycleOwnership {
	return LeaseLifecycleObserved
}

func (c *LeaseObserverCarrier) Run(ctx context.Context, lease Lease, ready func(Lease) error) error {
	if c == nil || ctx == nil || ready == nil {
		return ErrLeaseObserverInvalid
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrLeaseObserverClosed
	}
	reader := c.reader
	if reader == nil {
		c.mu.Unlock()
		return ErrLeaseObserverReaderRequired
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.cancel, c.done = cancel, done
	poll := c.poll
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		if c.done == done {
			c.cancel = nil
			c.done = nil
		}
		close(done)
		c.mu.Unlock()
	}()

	// Before readiness the observer polls; once ready it waits for the temporary tunnels topic (stop, expiry,
	// owner loss and target changes all move it) and otherwise re-reads only on the slow fallback.
	var changes *machineevents.Subscription
	var changeHub *machineevents.Hub
	defer func() {
		if changeHub != nil {
			shutdownCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_ = changeHub.Shutdown(shutdownCtx)
			stop()
		}
	}()
	lastETag := ""
	delay, pending := poll, 0
	for {
		observed, err := reader.Get(runCtx, lease.ID)
		if err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			return classifyLeaseObserverError(err)
		}
		if err := validateObservedLease(lease, observed); err != nil {
			return err
		}
		c.mu.Lock()
		c.observed = observed
		c.mu.Unlock()
		if observed.EndpointState == "custom_domain_not_ready" && observed.DomainCount == 0 {
			return ErrCustomDomainRequired
		}
		observed.CreateOperationID = lease.CreateOperationID
		switch {
		case isPublishedLease(observed):
			if observed.ETag != lastETag {
				if err := ready(observed); err != nil {
					return err
				}
				lastETag = observed.ETag
			}
			if waiter, ok := reader.(LeaseChangeWaiter); ok && changeHub == nil {
				hub, hubErr := machineevents.NewWithWaiter(machineevents.UserWaiter(func(waitCtx context.Context, known map[string]int64) (map[string]int64, error) {
					return waiter.WaitMachineEvents(waitCtx, lease.OwnerMachineID, known)
				}), 0)
				if hubErr != nil {
					return hubErr
				}
				changeHub, changes = hub, hub.Subscribe(machineevents.TopicTunnels)
				if hubErr := hub.Start(runCtx); hubErr != nil {
					return hubErr
				}
			}
		case observed.State == "expired":
			return ErrLeaseExpired
		case observed.State == "stopped", observed.State == "owner_disconnected":
			return ErrLeaseObserverTerminal
		}
		if lastETag != "" {
			if !changes.Wait(runCtx, leaseObserverIdleRefresh) {
				return nil
			}
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-runCtx.Done():
			timer.Stop()
			return nil
		}
		// Readiness usually lands within seconds: stay quick first, then back off.
		if pending++; pending > leaseObserverQuickReads {
			delay = nextLeaseObserverDelay(delay, poll)
		}
	}
}

// nextLeaseObserverDelay doubles the pending-readiness poll up to leaseObserverPendingCap
// (never below the configured interval).
func nextLeaseObserverDelay(delay, poll time.Duration) time.Duration {
	limit := leaseObserverPendingCap
	if poll > limit {
		limit = poll
	}
	if next := delay * 2; next < limit {
		return next
	}
	return limit
}

func (c *LeaseObserverCarrier) Close(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrLeaseObserverInvalid
	}
	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		return err
	}
	c.closed = true
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func validateObservedLease(expected, observed Lease) error {
	if !sameLeaseIdentity(expected, observed) {
		return fmt.Errorf("%w: lease identity changed", ErrLeaseObserverBinding)
	}
	if observed.Generation < expected.Generation || leaseGenerationForID(observed.ID, observed.ETag) != observed.Generation {
		return fmt.Errorf("%w: lease generation regressed", ErrLeaseObserverBinding)
	}
	return nil
}

func classifyLeaseObserverError(err error) error {
	if err == nil {
		return nil
	}
	var retryable interface{ Retryable() bool }
	if errors.As(err, &retryable) && retryable.Retryable() {
		return &RetryableCarrierError{Err: err}
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) {
		return &RetryableCarrierError{Err: err}
	}
	return err
}

var _ Carrier = (*LeaseObserverCarrier)(nil)
var _ LeaseLifecycleCarrier = (*LeaseObserverCarrier)(nil)
var _ LeaseReader = (*APILeaseClient)(nil)
