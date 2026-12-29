//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"net/http"
	goruntime "runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// managedSSHService owns optional SSH initialization independently from the
// machine's terminal and other services. Admission remains controlled by the
// authenticated machine policy; local reachability grants no authority.
type managedSSHService struct {
	disable       chan chan error
	refresh       chan struct{} // Refresh
	host          *managedssh.Host
	attemptCancel context.CancelFunc
	gate          server.CapabilityGate
	initialize    func(context.Context) (Service, error)
	cleanup       func(context.Context) error
	retarget      func(context.Context)
	// probe asks the machine's sshd (nil error: it answers); ok is false when there is nothing to ask yet.
	probe             func(context.Context) (ok bool, err error)
	probedAt          time.Time
	answered          bool // the last probe's result
	unreachable       atomic.Bool
	interval, timeout time.Duration
	mu                sync.Mutex
	cancel            context.CancelFunc
	done              chan struct{}
	health            health.Capability
	shutdownErr       error
	lastUnavailable   string // the last logged reason managed SSH could not start (logged once per change)
}

// warnManagedSSH is diagnosticlog.TryWarn; a variable so tests see the warnings.
var warnManagedSSH = diagnosticlog.TryWarn

// lastManagedSSHOff is the last reason logged by warnManagedSSHOff: each reason is logged once per process.
var lastManagedSSHOff sync.Map

// warnManagedSSHOff logs why managed SSH is not started, once per message, so telemetry sees it.
func warnManagedSSHOff(message string, args ...any) {
	if _, seen := lastManagedSSHOff.LoadOrStore(message, true); !seen {
		warnManagedSSH(message, args...)
	}
}

func newProductionManagedSSH(controlURL string, transport http.RoundTripper, registration runtimeidentity.Registration, registered func() (runtimeidentity.Registration, error), identity managedSSHIdentitySource, caSets *managedSSHCASets, generation uint64, workerEpoch uint64, gate server.CapabilityGate, keyEvents *machineevents.Subscription, audit managedssh.SessionAudit) (*managedssh.Host, Service, error) {
	if registration.MachineID == "" || registration.InstallationGeneration < 1 || identity == nil || caSets == nil || generation == 0 || gate == nil || keyEvents == nil {
		return nil, nil, ErrProductionInvalid
	}
	if registration.SSHUser == "" && registration.SSHPort == 0 {
		warnManagedSSHOff("managed SSH is off: this machine registered no SSH target, so pb ssh to it cannot work", "reason", "no_ssh_target")
		return nil, nil, nil
	}
	if registration.SSHUser == "" || registration.SSHPort == 0 {
		warnManagedSSHOff("managed SSH is off: this machine's SSH target is incomplete, so pb ssh to it cannot work", "reason", "incomplete_ssh_target", "ssh_port", registration.SSHPort)
		return nil, nil, ErrManagedSSHUnavailable
	}
	host, err := managedssh.NewHost(managedssh.HostConfig{ProbeTimeout: 3 * time.Second, DialTimeout: 10 * time.Second, Audit: audit, LoginDenied: managedssh.SystemRemoteLoginDenied, Sources: managedSSHSources()})
	if err != nil {
		return nil, nil, err
	}
	service := &managedSSHService{host: host, gate: gate, interval: 5 * time.Second, timeout: 45 * time.Second, cleanup: func(ctx context.Context) error {
		return caSets.removeWhileOff(ctx, func() error { return cleanupProductionManagedSSH(ctx, registration) })
	}, initialize: func(ctx context.Context) (Service, error) {
		return initializeProductionManagedSSH(ctx, host, controlURL, transport, currentSSHPort(registration, registered), identity, caSets, generation, workerEpoch, keyEvents)
	}}
	service.answered = true
	service.probe = func(ctx context.Context) (bool, error) {
		target, ok := host.Target()
		port := target.Port
		if !ok && goruntime.GOOS != "windows" { // sshd was already stopped at start
			port = currentSSHPort(registration, registered).SSHPort
		}
		if port == 0 {
			return false, nil
		}
		_, err := managedssh.ProbeLoopbackSSH(ctx, port, 3*time.Second)
		return true, err
	}
	if goruntime.GOOS != "windows" { // Windows serves the port of its installed sshd generation
		service.retarget = func(ctx context.Context) {
			target, ok := host.Target()
			if port := currentSSHPort(registration, registered).SSHPort; ok && port != target.Port {
				if _, err := host.ReconcileTarget(ctx, target.Generation, port); err != nil {
					diagnosticlog.TryWarn("managed SSH keeps its previous port: the configured one does not answer", "port", port, "error", err)
				}
			}
		}
	}
	return host, service, nil
}

// currentSSHPort is the startup registration with the port `pb config set ssh-target-port` last saved: the running
// worker follows it without a restart.
func currentSSHPort(registration runtimeidentity.Registration, registered func() (runtimeidentity.Registration, error)) runtimeidentity.Registration {
	if current, err := registered(); err == nil && current.SSHPort != 0 &&
		current.MachineID == registration.MachineID && current.InstallationGeneration == registration.InstallationGeneration {
		registration.SSHPort = current.SSHPort
	}
	return registration
}

func (s *managedSSHService) Start(ctx context.Context) error {
	if ctx == nil || s.gate == nil || s.initialize == nil || s.interval <= 0 || s.timeout <= 0 {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return ErrProductionInvalid
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel, s.done = cancel, make(chan struct{})
	s.disable, s.refresh = make(chan chan error), make(chan struct{}, 1)
	s.health = health.Capability{State: health.Unavailable, Reason: "disabled"}
	go s.run(runCtx)
	return nil
}

func (s *managedSSHService) run(ctx context.Context) {
	defer safego.Report()
	defer close(s.done)
	var authority Service
	cleanupPending := false
	localCleanupPending := true
	stopAuthority := func() error {
		if authority == nil {
			return nil
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.timeout)
		defer cancel()
		err := authority.Shutdown(shutdownCtx)
		if err == nil {
			authority = nil
		}
		return err
	}
	defer func() { err := stopAuthority(); s.mu.Lock(); s.shutdownErr = err; s.mu.Unlock() }()
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		if localCleanupPending && s.gate.Enabled("ssh.v1") {
			// Managed SSH is on (the persisted policy holds across a restart): the keys on disk are
			// the last verified set and stay until the authority answers (F5-08).
			localCleanupPending = false
		}
		if localCleanupPending {
			if err := s.cleanupPersisted(ctx); err != nil {
				s.setHealth(health.Unavailable, "cleanup_failed")
			} else {
				localCleanupPending = false
			}
		}
		if cleanupPending {
			if err := stopAuthority(); err != nil {
				s.setHealth(health.Unavailable, "cleanup_failed")
			} else {
				cleanupPending = false
			}
		}
		if !s.gate.Enabled("ssh.v1") {
			running := authority != nil
			err := stopAuthority()
			if err == nil && running {
				localCleanupPending = true // turned off: its keys go on the next pass
			}
			if err != nil {
				s.setHealth(health.Unavailable, "cleanup_failed")
			} else {
				if !localCleanupPending {
					s.setHealth(health.Unavailable, "disabled")
				}
			}
		} else if authority == nil && !cleanupPending && !localCleanupPending {
			attemptCtx, cancel := context.WithTimeout(ctx, s.timeout)
			s.mu.Lock()
			s.attemptCancel = cancel
			s.mu.Unlock()
			epoch := s.host.RefreshEpoch()
			candidate, err := s.initialize(attemptCtx)
			if err == nil && candidate == nil {
				err = ErrManagedSSHUnavailable
			}
			if err == nil && !s.gate.Enabled("ssh.v1") {
				err = context.Canceled
			}
			if err == nil {
				err = candidate.Start(ctx)
			}
			cancel()
			s.mu.Lock()
			s.attemptCancel = nil
			s.mu.Unlock()
			if err != nil {
				s.host.RefreshEnded(epoch, false)
				if candidate != nil {
					shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), s.timeout)
					cleanupErr := candidate.Shutdown(shutdownCtx)
					if cleanupErr != nil {
						authority, cleanupPending = candidate, true
					}
					shutdownCancel()
				}
				s.setHealth(health.Unavailable, "target_or_authority_unavailable")
				if reason := err.Error(); reason != s.lastUnavailable {
					s.lastUnavailable = reason
					warnManagedSSH("managed SSH is unavailable: pb ssh to this machine cannot work until this clears", "error", err)
				}
			} else {
				s.lastUnavailable = ""
				authority = candidate
				s.setHealth(health.Ready, "")
			}
		}
		s.observeServer(ctx, time.Now())
		if authority != nil && !cleanupPending && s.gate.Enabled("ssh.v1") {
			if s.retarget != nil {
				s.retarget(ctx)
			}
			if provider, ok := authority.(capabilityHealthProvider); ok {
				current := provider.CapabilityHealth()
				s.mu.Lock()
				s.health = current
				s.mu.Unlock()
			}
		}
		select {
		case <-ctx.Done():
			return
		case acknowledgement := <-s.disable:
			err := errors.Join(stopAuthority(), s.cleanupPersisted(ctx))
			if err != nil {
				cleanupPending = true
				localCleanupPending = true
				s.setHealth(health.Unavailable, "cleanup_failed")
			} else {
				s.setHealth(health.Unavailable, "disabled")
			}
			acknowledgement <- err
		case <-s.refresh:
			// Turning SSH off did not end this authority: a new one asks at once, the old one on its own time.
			cleanupPending = cleanupPending || authority != nil && s.host.NeedsRefresh()
		case <-ticker.C:
		}
	}
}

// sshProbeInterval spaces the probes of the machine's sshd.
const sshProbeInterval = 30 * time.Second

// observeServer records whether the machine's sshd answers once two probes in a row agree, so a restarting sshd reports
// nothing. Prior art: Tailscale's Hostinfo, which a peer hears of only when it changes.
func (s *managedSSHService) observeServer(ctx context.Context, now time.Time) {
	if s.probe == nil || !s.gate.Enabled("ssh.v1") {
		s.unreachable.Store(false)
		s.answered, s.probedAt = true, time.Time{}
		return
	}
	if now.Sub(s.probedAt) < sshProbeInterval {
		return
	}
	s.probedAt = now
	ok, err := s.probe(ctx)
	if !ok || ctx.Err() != nil {
		return
	}
	if answers := err == nil; answers == s.answered {
		s.unreachable.Store(!answers)
	} else {
		s.answered = answers
	}
}

// ServerUnreachable reports that the machine's sshd does not answer.
func (s *managedSSHService) ServerUnreachable() bool { return s.unreachable.Load() }

func (s *managedSSHService) setHealth(state health.State, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.health = health.Capability{State: state, Reason: reason}
	if state != health.Ready && reason != "disabled" {
		s.health.RetryAfterMs = uint64(s.interval / time.Millisecond)
	}
}
func (s *managedSSHService) CapabilityHealth() health.Capability {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.health
}
func (s *managedSSHService) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.shutdownErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Refresh asks for the keys and the revoked list now, not at the next tick: the policy turned SSH on.
func (s *managedSSHService) Refresh() {
	s.mu.Lock()
	refresh := s.refresh
	s.mu.Unlock()
	select {
	case refresh <- struct{}{}:
	default:
	}
}

func (s *managedSSHService) Disable(ctx context.Context) error {
	if ctx == nil {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	cancel, attemptCancel, done, requests := s.cancel, s.attemptCancel, s.done, s.disable
	s.mu.Unlock()
	if cancel == nil {
		return s.cleanupPersisted(ctx)
	}
	if attemptCancel != nil {
		attemptCancel()
	}
	acknowledgement := make(chan error, 1)
	select {
	case requests <- acknowledgement:
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-acknowledgement:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *managedSSHService) cleanupPersisted(ctx context.Context) error {
	if s.cleanup == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.cleanup(bounded)
}
