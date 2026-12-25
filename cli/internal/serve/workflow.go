package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

const DefaultDrainTimeout = 10 * time.Second

var (
	ErrInvalidSource         = errors.New("invalid serve source")
	ErrLeaseReadinessTimeout = errors.New("tunnel readiness timed out")
)

type LifecycleEvent struct {
	Operation string
	Result    string
	Duration  time.Duration
}

type ForegroundConfig struct {
	Name             string
	Duration         time.Duration
	LeaseClient      tunnellease.LeaseClient
	Carrier          tunnellease.Carrier
	OwnerMachineID   string
	OwnerSessionID   string
	OwnerSessionKind string
	AccessMode       string
	// Target is the origin of the tunnel: the authenticated carrier connects to
	// this HTTP/HTTPS/h2c, Unix, or TCP target.
	Target       *tunnellease.LeaseTarget
	UserDeadline *time.Time
	ReadyTimeout time.Duration
	DrainTimeout time.Duration
	Observe      func(LifecycleEvent)
	// Stderr receives the session create retry notices; nil means os.Stderr.
	Stderr io.Writer
}

type Foreground struct {
	Lease   tunnellease.Lease
	done    chan struct{}
	result  error
	session *tunnellease.Session
	cancel  context.CancelFunc
	once    sync.Once
}

func validForegroundTarget(target tunnellease.LeaseTarget) bool {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" {
		return false
	}
	address := strings.TrimSpace(target.Address)
	return address != "" && len(address) <= 512 && !strings.ContainsAny(address, "\x00\r\n")
}

func StartForeground(ctx context.Context, config ForegroundConfig) (*Foreground, error) {
	startedAt := time.Now()
	emit := func(operation, result string, since time.Time) {
		if config.Observe != nil {
			config.Observe(LifecycleEvent{Operation: operation, Result: result, Duration: time.Since(since)})
		}
	}
	if ctx == nil || config.LeaseClient == nil || config.Carrier == nil || config.Name == "" || config.Duration < 0 || config.Target == nil || !validForegroundTarget(*config.Target) {
		emit("validation", "failed", startedAt)
		return nil, ErrInvalidSource
	}
	if config.ReadyTimeout <= 0 {
		config.ReadyTimeout = tunnellease.LeasePublicationTimeout
	}
	if config.DrainTimeout <= 0 {
		config.DrainTimeout = DefaultDrainTimeout
	}
	emit("validation", "ok", startedAt)
	leaseCtx, cancelLease := context.WithCancel(context.WithoutCancel(ctx))
	type readinessResult struct {
		lease tunnellease.Lease
		err   error
	}
	ready := make(chan readinessResult, 1)
	leaseDone := make(chan error, 1)
	session, err := tunnellease.Start(leaseCtx, tunnellease.SessionConfig{
		LeaseClient: config.LeaseClient, Carrier: config.Carrier,
		OwnerMachineID: config.OwnerMachineID, OwnerSessionID: config.OwnerSessionID, OwnerSessionKind: config.OwnerSessionKind,
		Target:     *config.Target,
		AccessMode: config.AccessMode, UserDeadline: config.UserDeadline,
		Duration:  config.Duration,
		Interrupt: ctx, // leaseCtx is detached from Ctrl-C
		Stderr:    config.Stderr,
	})
	if err != nil {
		cancelLease()
		emit("cleanup", eventResult(err), time.Now())
		return nil, err
	}
	go func() {
		leaseDone <- session.Wait()
	}()
	go func() {
		lease, readyErr := session.WaitReady(leaseCtx)
		select {
		case ready <- readinessResult{lease: lease, err: readyErr}:
		case <-leaseCtx.Done():
		}
	}()

	cleanup := func(primary error) error {
		cleanupStartedAt := time.Now()
		cancelLease()
		releaseCtx, cancelRelease := context.WithTimeout(context.Background(), config.DrainTimeout)
		leaseErr := session.Stop(releaseCtx)
		cancelRelease()
		result := errors.Join(primary, leaseErr)
		emit("cleanup", eventResult(result), cleanupStartedAt)
		return result
	}

	timer := time.NewTimer(config.ReadyTimeout)
	defer timer.Stop()
	var lease tunnellease.Lease
	select {
	case result := <-ready:
		if result.err != nil {
			return nil, cleanup(fmt.Errorf("create temporary tunnel: %w", result.err))
		}
		lease = result.lease
		if lease.EndpointState != "ready" || lease.Endpoint == "" || lease.State != "ready" && lease.State != "origin_unavailable" {
			return nil, cleanup(errors.New("temporary tunnel became ready without a public URL"))
		}
		emit("readiness", "ok", startedAt)
	case err = <-leaseDone:
		if err == nil {
			err = errors.New("temporary tunnel stopped before readiness")
		}
		return nil, cleanup(fmt.Errorf("create temporary tunnel: %w", err))
	case <-timer.C:
		emit("readiness", "timeout", startedAt)
		return nil, cleanup(ErrLeaseReadinessTimeout)
	case <-ctx.Done():
		return nil, cleanup(context.Cause(ctx))
	}

	foreground := &Foreground{Lease: lease, done: make(chan struct{}), session: session, cancel: cancelLease}
	go func() {
		defer safego.Report()
		var primary error
		var expiry <-chan time.Time
		var expiryTimer *time.Timer
		if lease.UserDeadline != nil {
			remaining := serverclock.Until(lease.UserDeadline.UTC())
			if remaining < 0 {
				remaining = 0
			}
			expiryTimer = time.NewTimer(remaining)
			expiry = expiryTimer.C
			defer expiryTimer.Stop()
		}
		select {
		case primary = <-leaseDone:
		case <-expiry:
		case <-ctx.Done():
			primary = context.Cause(ctx)
		}
		foreground.stop(config.DrainTimeout, primary, config.Observe)
		close(foreground.done)
	}()
	return foreground, nil
}

func (f *Foreground) Wait() error {
	<-f.done
	return f.result
}

func (f *Foreground) stop(timeout time.Duration, primary error, observe func(LifecycleEvent)) error {
	f.once.Do(func() {
		startedAt := time.Now()
		if f.cancel != nil {
			f.cancel()
		}
		stopCtx, cancelStop := context.WithTimeout(context.Background(), timeout)
		leaseErr := f.session.Stop(stopCtx)
		cancelStop()
		if onlyContextCause(primary, context.Canceled) {
			primary = nil
		}
		f.result = errors.Join(primary, leaseErr)
		if observe != nil {
			observe(LifecycleEvent{Operation: "drain", Result: eventResult(f.result), Duration: time.Since(startedAt)})
		}
	})
	return f.result
}

func eventResult(err error) string {
	if err == nil {
		return "ok"
	}
	if onlyContextCause(err, context.Canceled) {
		return "canceled"
	}
	if onlyContextCause(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "failed"
}

func onlyContextCause(err, cause error) (matches bool) {
	if err == nil || cause == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			matches = false
		}
	}()

	remaining := 64
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil {
			return false
		}
		remaining--
		if remaining < 0 {
			return false
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return errors.Is(current, cause)
			}
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			if child := wrapped.Unwrap(); child != nil {
				return visit(child)
			}
		}
		return errors.Is(current, cause)
	}
	return visit(err)
}
