package privatetunnelproxy

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"sync"
	"time"
)

// PACConfigurator owns only the trusted local PAC setting installed by hostd.
// Recover must restore or reconcile an interrupted prior transaction before a
// new proxy setting is installed. Implementations must never accept network
// PAC discovery or WPAD as Paperboat configuration.
type PACConfigurator interface {
	Recover(context.Context) error
	Install(context.Context, string) error
	Refresh(context.Context, string) error
	Remove(context.Context) error
}

type AccessServiceConfig struct {
	Proxy        AccessProxyConfig
	Configurator PACConfigurator
	// PollInterval bounds discovery latency for newly created private routes.
	PollInterval time.Duration
	// NoDesktop reports a configurator error that means there is no desktop setting to configure yet (a Linux
	// host whose user has not logged in to a desktop). The proxy then serves anyway (ssh and explicit proxy
	// users need no PAC) and installing is retried at the polling cadence, without reporting. Optional.
	NoDesktop func(error) bool
}

// AccessService owns the local CONNECT listener and its system PAC setting as
// one hostd lifecycle. It starts the listener before publishing the PAC URL,
// and removes the PAC setting before closing the listener.
type AccessService struct {
	config AccessServiceConfig

	lifecycle sync.Mutex
	mu        sync.Mutex
	proxy     *AccessProxy
	running   bool
	cancel    context.CancelFunc
	done      chan struct{}
	pacURL    string
	handed    bool // another hostd took over: the system setting is its own now
}

func NewAccessService(config AccessServiceConfig) (*AccessService, error) {
	if config.Proxy.Source == nil || config.Configurator == nil {
		return nil, ErrAccessProxyInvalid
	}
	if config.PollInterval == 0 {
		config.PollInterval = 2 * time.Second
	}
	if config.PollInterval < 10*time.Millisecond || config.PollInterval > time.Minute {
		return nil, ErrAccessProxyInvalid
	}
	return &AccessService{config: config}, nil
}

// ConfiguratorError marks a failure of the system PAC configuration, as opposed to the proxy itself: a host
// with no interactive desktop to configure (a Windows LocalSystem hostd) can still serve temporary tunnels without it.
type ConfiguratorError struct{ Err error }

func (e *ConfiguratorError) Error() string { return e.Err.Error() }
func (e *ConfiguratorError) Unwrap() error { return e.Err }

// Start owns the listener and discovery retries. A discovery outage leaves
// system settings untouched; PACURL reports ready only after a valid snapshot
// has been published and installed, which it is only while it sends something to the proxy. Platform installation failures are errors.
func (s *AccessService) Start(ctx context.Context) error {
	if s == nil || ctx == nil {
		return ErrAccessProxyInvalid
	}
	if supportref.FromContext(ctx) == "" {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || s.proxy != nil {
		return ErrAccessProxyInvalid
	}
	noDesktop := func(err error) bool { return s.config.NoDesktop != nil && s.config.NoDesktop(err) }
	runContext, cancel := context.WithCancel(ctx)
	proxy, err := StartAccessProxy(ctx, s.config.Proxy)
	if err != nil {
		cancel()
		return err
	}
	discoveryContext, discoveryCancel := context.WithTimeout(runContext, 15*time.Second)
	pacURL, err := proxy.publishPAC(discoveryContext, "")
	discoveryCancel()
	discoveryFailed := err != nil
	// Recovery comes after the listener and the routes, right before the install: after a crash or an update browsers
	// are then without the setting only for a moment.
	recoverFirst := false
	if recoverErr := s.config.Configurator.Recover(ctx); recoverErr != nil {
		if !noDesktop(recoverErr) {
			cancel()
			return errors.Join(&ConfiguratorError{Err: recoverErr}, proxy.Close())
		}
		recoverFirst = true
	}
	if err != nil {
		// Discovery is an availability dependency, not permission to publish an
		// invented empty route set. Keep the listener unpublished and retry below.
		pacURL, recoverFirst = "", true
		if ctx.Err() != nil {
			cancel()
			return errors.Join(err, ctx.Err(), context.Cause(ctx), proxy.Close())
		}
		observePrivateAccessAttempt(runContext, err)
	} else if recoverFirst || proxy.idle() {
		pacURL, recoverFirst = "", true // the monitor also withdraws what a hostd before this one left, for example with the exit node turned off since
	} else if err := s.config.Configurator.Install(ctx, pacURL); err != nil {
		if !noDesktop(err) {
			cancel()
			return errors.Join(&ConfiguratorError{Err: err}, proxy.Close())
		}
		pacURL, recoverFirst = "", true
	}
	s.proxy = proxy
	s.running = true
	s.cancel = cancel
	s.done = make(chan struct{})
	s.pacURL = pacURL
	go s.monitor(runContext, proxy, s.done, discoveryFailed, recoverFirst)
	return nil
}

func (s *AccessService) Shutdown(ctx context.Context) error {
	if s == nil || ctx == nil {
		return ErrAccessProxyInvalid
	}
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	if !s.running || s.proxy == nil {
		s.mu.Unlock()
		return nil
	}
	proxy := s.proxy
	s.running = false
	s.cancel()
	done := s.done
	s.mu.Unlock()
	// The monitor's network and platform operations share the cancelled run
	// context. Join it before removing settings or closing the listener.
	<-done
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proxy = nil
	if s.handed {
		return proxy.Close()
	}
	err := s.config.Configurator.Remove(ctx)
	if s.config.NoDesktop != nil && s.config.NoDesktop(err) {
		err = nil
	}
	return errors.Join(err, proxy.Close())
}

// StopAccepting is the first step of a drain: the hostd that takes over needs the port and owns the system setting from
// now on. Streams that are open go on until Shutdown.
func (s *AccessService) StopAccepting(ctx context.Context) error {
	if s == nil || ctx == nil {
		return ErrAccessProxyInvalid
	}
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	if !s.running || s.proxy == nil || s.handed {
		s.mu.Unlock()
		return nil
	}
	proxy, done := s.proxy, s.done
	s.handed = true
	s.cancel()
	s.mu.Unlock()
	<-done
	var err error
	// macOS: this hostd's own registration with the machine guard, beside the new one's.
	if own, ok := s.config.Configurator.(interface{ Release(context.Context) error }); ok {
		err = own.Release(ctx)
	}
	return errors.Join(err, proxy.StopAccepting())
}

func (s *AccessService) PACURL() (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.proxy == nil || s.pacURL == "" {
		return "", false
	}
	return s.pacURL, true
}

func (s *AccessService) monitor(ctx context.Context, proxy *AccessProxy, done chan struct{}, failureEpisode, recoverInstall bool) {
	defer safego.Report()
	defer close(done)
	timer := time.NewTimer(s.config.PollInterval)
	defer timer.Stop()
	var pending string
	exit, told := proxy.publishedExit(), time.Time{} // when open browsers have read the PAC of the last change
	delay := s.config.PollInterval
	due := time.Now().Add(delay)
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
		routes := proxy.readRoutes(ctx)
		changed := routes.ExitNode != exit
		if changed {
			exit, told = routes.ExitNode, time.Now().Add(browserReadsPAC)
		} else if !time.Now().Before(told) {
			proxy.endOtherExits(exit) // also when no browser can be told: the proxy itself takes the new way
		}
		// Only the server is asked less often after failures: an exit node chosen or turned off here is not kept waiting.
		if time.Now().Before(due) && !proxy.exitChanged(routes) {
			timer.Reset(s.config.PollInterval)
			continue
		}
		attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
		s.mu.Lock()
		current := s.pacURL
		s.mu.Unlock()
		// Retry the recorded candidate before discovery can retire its PAC body.
		// A failed platform write may have installed this URL on some interfaces.
		next := pending
		var err error
		if next == "" {
			next, err = proxy.publishPAC(attempt, current)
		}
		switch {
		case err != nil:
		case proxy.idle(): // the user's own setting is back; an open browser sees that at once, like any change of it
			if current != "" || recoverInstall {
				if err = s.config.Configurator.Remove(attempt); err == nil {
					s.mu.Lock()
					s.pacURL = ""
					s.mu.Unlock()
					pending, recoverInstall = "", false
				}
			}
		case next != current:
			pending = next
			if current == "" {
				if recoverInstall {
					err = s.config.Configurator.Recover(attempt)
				}
				if err == nil {
					err = s.config.Configurator.Install(attempt, next)
					recoverInstall = err != nil
				}
			} else {
				err = s.config.Configurator.Refresh(attempt, next)
			}
			if err == nil {
				s.mu.Lock()
				s.pacURL = next
				s.mu.Unlock()
				pending = ""
			}
		}
		if err != nil {
			if s.config.NoDesktop != nil && s.config.NoDesktop(err) {
				recoverInstall = true // retried quietly until a desktop session appears
			} else if !failureEpisode {
				observePrivateAccessAttempt(ctx, err)
				failureEpisode = true
			}
		} else if failureEpisode {
			failureEpisode = false
			if recorder := diagnostics.FromContext(ctx); recorder != nil {
				if recordErr := recorder.RecordWithSupportReference("runtime", "recovered", "info", supportref.FromContext(ctx), map[string]string{"operation": "tunnel_attachment", "outcome": "success"}); recordErr != nil {
					errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "tunnel_attachment", "diagnostic_storage", "diagnostic_storage_unavailable", recordErr)
				}
			}
			errorreport.Current().Lifecycle(ctx, "config", "tunnel_attachment", "recovered", "success")
		}
		cancel()
		if changed {
			told = time.Now().Add(browserReadsPAC)
		}
		// A failing poll backs off (a revoked or signed-out machine would otherwise ask the
		// server every few seconds forever); the first success returns to the normal cadence.
		delay = nextPollDelay(delay, s.config.PollInterval, err != nil)
		due = time.Now().Add(delay)
		timer.Reset(s.config.PollInterval)
		if wait := time.Until(told); wait > 0 && wait < s.config.PollInterval {
			timer.Reset(wait)
		}
	}
}

// browserReadsPAC is how long an open browser gets to read the PAC after the system setting changed (at most
// 250 ms of waiting, then one loopback request). Connections on the old way end after it: a browser that has not read the
// new PAC yet would only open them the old way again.
var browserReadsPAC = 1500 * time.Millisecond

// maxFailedPollDelay bounds the wait between failing private-access polls.
const maxFailedPollDelay = time.Minute

// nextPollDelay is the wait before the next poll: the base interval after a success, doubling up
// to maxFailedPollDelay after each consecutive failure.
func nextPollDelay(current, base time.Duration, failed bool) time.Duration {
	if !failed {
		return base
	}
	return min(max(current*2, base), maxFailedPollDelay)
}

func observePrivateAccessAttempt(ctx context.Context, err error) {
	if errorreport.HTTPAttemptObserved(err) {
		return
	}
	fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "tunnel_attachment", "lifecycle", "local_access_failed", err)
	if fault.Outcome != "canceled" {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "tunnel_attachment", "lifecycle", "local_access_failed", err)
	}
}
