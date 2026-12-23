package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
)

var ErrLeaseReadinessTimeout = errors.New("tunnel readiness timed out")

// LeaseSession is the canonical v1 foreground lease lifecycle. A session
// owns renewal, carrier reconnect, and revocation; serve only publishes its
// endpoint after WaitReady succeeds.
type LeaseSession interface {
	WaitReady(context.Context) (tunnellease.Lease, error)
	Wait() error
	Stop(context.Context) error
}

// LeaseSessionStarter creates a session after the loopback origin listener
// has selected its actual port.
type LeaseSessionStarter func(context.Context, uint16) (LeaseSession, error)

type LifecycleEvent struct {
	Operation string
	Result    string
	Duration  time.Duration
}

type ForegroundConfig struct {
	Source     Source
	Name       string
	Duration   time.Duration
	Indefinite bool
	SPA        bool
	Session    LeaseSessionStarter
	// LeaseClient and Carrier are the production composition boundary for the
	// canonical foreground tunnel session. When both are supplied and Session
	// is nil, StartForeground creates the session after the listener chooses its
	// actual port. No URL is published until that session reports readiness.
	LeaseClient      tunnellease.LeaseClient
	Carrier          tunnellease.Carrier
	OwnerMachineID   string
	OwnerSessionID   string
	OwnerSessionKind string
	AccessMode       string
	TargetScheme     string
	// Target is the origin supplied to a canonical tunnel lease. When set,
	// StartForeground skips the retired static loopback listener and lets the
	// authenticated tunnel carrier connect to this explicit HTTP/HTTPS/h2c,
	// Unix, or TCP target. It is valid only for the automatic LeaseClient plus
	// Carrier workflow.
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
	server  *Server
	done    chan struct{}
	result  error
	session LeaseSession
	cancel  context.CancelFunc
	once    sync.Once
}

func cleanupForegroundStartup(server *Server, cancel context.CancelFunc, timeout time.Duration, primary error, observe func(LifecycleEvent)) error {
	startedAt := time.Now()
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), timeout)
	var shutdownErr error
	if server != nil {
		shutdownErr = server.Shutdown(drainCtx)
	}
	cancelDrain()
	cancel()
	result := errors.Join(primary, shutdownErr)
	if observe != nil {
		observe(LifecycleEvent{Operation: "cleanup", Result: eventResult(result), Duration: time.Since(startedAt)})
	}
	return result
}

func validForegroundTarget(target tunnellease.LeaseTarget) bool {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" && scheme != "h2c" && scheme != "unix" && scheme != "tcp" {
		return false
	}
	address := strings.TrimSpace(target.Address)
	return address != "" && len(address) <= 512 && !strings.ContainsAny(address, "\x00\r\n")
}

func foregroundServerDone(server *Server) <-chan error {
	if server == nil {
		return nil
	}
	return server.Done()
}

func StartForeground(ctx context.Context, config ForegroundConfig) (*Foreground, error) {
	startedAt := time.Now()
	emit := func(operation, result string, since time.Time) {
		if config.Observe != nil {
			config.Observe(LifecycleEvent{Operation: operation, Result: result, Duration: time.Since(since)})
		}
	}
	autoSession := config.Session == nil && config.LeaseClient != nil && config.Carrier != nil
	partialSession := config.LeaseClient != nil && config.Carrier == nil || config.LeaseClient == nil && config.Carrier != nil
	targetWorkflow := config.Target != nil
	if ctx == nil || partialSession || config.Session != nil && (config.LeaseClient != nil || config.Carrier != nil) || config.Session == nil && !autoSession || config.Name == "" || config.Duration < 0 || targetWorkflow && !autoSession || targetWorkflow && !validForegroundTarget(*config.Target) || !autoSession && config.Session == nil && config.Indefinite == (config.Duration > 0) {
		emit("validation", "failed", startedAt)
		return nil, ErrInvalidSource
	}
	if config.ReadyTimeout <= 0 {
		config.ReadyTimeout = tunnellease.LeasePublicationTimeout
	}
	if config.DrainTimeout <= 0 {
		config.DrainTimeout = DefaultDrainTimeout
	}
	var server *Server
	var err error
	if !targetWorkflow {
		var handler http.Handler
		handler, err = NewHandler(HandlerConfig{Source: config.Source, SPA: config.SPA})
		if err != nil {
			emit("validation", "failed", startedAt)
			return nil, err
		}
		listenerStartedAt := time.Now()
		server, err = Start(handler)
		if err != nil {
			emit("listener_start", "failed", listenerStartedAt)
			return nil, fmt.Errorf("start static server: %w", err)
		}
		emit("listener_start", "ok", listenerStartedAt)
	}
	emit("validation", "ok", startedAt)
	leaseCtx, cancelLease := context.WithCancel(context.WithoutCancel(ctx))
	type readinessResult struct {
		lease tunnellease.Lease
		err   error
	}
	ready := make(chan readinessResult, 1)
	leaseDone := make(chan error, 1)
	var session LeaseSession
	var readyLease tunnellease.Lease
	sessionStarter := config.Session
	if autoSession {
		sessionStarter = func(sessionCtx context.Context, port uint16) (LeaseSession, error) {
			target := tunnellease.LeaseTarget{}
			if config.Target != nil {
				target = *config.Target
			} else {
				targetScheme := config.TargetScheme
				if targetScheme == "" {
					targetScheme = "http"
				}
				target = tunnellease.LeaseTarget{Scheme: targetScheme, Address: net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))}
			}
			lifecycle := tunnellease.LeaseLifecycleOwned
			if carrier, ok := config.Carrier.(tunnellease.LeaseLifecycleCarrier); ok {
				lifecycle = carrier.LeaseLifecycleOwnership()
			}
			return tunnellease.Start(sessionCtx, tunnellease.SessionConfig{
				LeaseClient: config.LeaseClient, Carrier: config.Carrier,
				OwnerMachineID: config.OwnerMachineID, OwnerSessionID: config.OwnerSessionID, OwnerSessionKind: config.OwnerSessionKind,
				Target:     target,
				AccessMode: config.AccessMode, UserDeadline: config.UserDeadline,
				Duration: config.Duration, LeaseLifecycle: lifecycle,
				Interrupt: ctx, // sessionCtx is detached from Ctrl-C
				Stderr:    config.Stderr,
			})
		}
	}
	if sessionStarter != nil {
		var port uint16
		if server != nil {
			port = server.Port()
		}
		session, err = sessionStarter(leaseCtx, port)
		if err != nil {
			return nil, cleanupForegroundStartup(server, cancelLease, config.DrainTimeout, err, config.Observe)
		}
		if session == nil {
			return nil, cleanupForegroundStartup(server, cancelLease, config.DrainTimeout, errors.New("tunnel session starter returned no session"), config.Observe)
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
	}

	cleanup := func(primary error) error {
		cleanupStartedAt := time.Now()
		cancelLease()
		drainCtx, cancelDrain := context.WithTimeout(context.Background(), config.DrainTimeout)
		var shutdownErr error
		if server != nil {
			shutdownErr = server.Shutdown(drainCtx)
		}
		cancelDrain()
		releaseCtx, cancelRelease := context.WithTimeout(context.Background(), config.DrainTimeout)
		leaseErr := session.Stop(releaseCtx)
		cancelRelease()
		result := errors.Join(primary, shutdownErr, leaseErr)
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
		readyLease = lease
		if lease.EndpointState != "ready" || lease.Endpoint == "" || lease.State != "ready" && lease.State != "origin_unavailable" {
			return nil, cleanup(errors.New("temporary tunnel became ready without a public URL"))
		}
		emit("readiness", "ok", startedAt)
	case err = <-leaseDone:
		if err == nil {
			err = errors.New("temporary tunnel stopped before readiness")
		}
		return nil, cleanup(fmt.Errorf("create temporary tunnel: %w", err))
	case err = <-foregroundServerDone(server):
		return nil, cleanup(fmt.Errorf("static server stopped before readiness: %w", err))
	case <-timer.C:
		emit("readiness", "timeout", startedAt)
		return nil, cleanup(ErrLeaseReadinessTimeout)
	case <-ctx.Done():
		return nil, cleanup(context.Cause(ctx))
	}

	foreground := &Foreground{Lease: readyLease, server: server, done: make(chan struct{}), session: session, cancel: cancelLease}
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
		case primary = <-foregroundServerDone(server):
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
		drainCtx, cancelDrain := context.WithTimeout(context.Background(), timeout)
		var shutdownErr error
		if f.server != nil {
			shutdownErr = f.server.Shutdown(drainCtx)
		}
		cancelDrain()
		stopCtx, cancelStop := context.WithTimeout(context.Background(), timeout)
		leaseErr := f.session.Stop(stopCtx)
		cancelStop()
		if onlyContextCause(primary, context.Canceled) {
			primary = nil
		}
		f.result = errors.Join(primary, shutdownErr, leaseErr)
		if observe != nil {
			observe(LifecycleEvent{Operation: "drain", Result: eventResult(f.result), Duration: time.Since(startedAt)})
			observe(LifecycleEvent{Operation: "listener_stop", Result: eventResult(shutdownErr), Duration: time.Since(startedAt)})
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
