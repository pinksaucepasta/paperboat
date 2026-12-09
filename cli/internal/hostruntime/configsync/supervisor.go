package configsync

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

var (
	ErrSupervisorInvalid = errors.New("invalid config sync supervisor")
	ErrCredentialInvalid = errors.New("invalid config sync credential")
)

type SupervisorConfig struct {
	Credentials        CredentialSource
	Factory            RuntimeFactory
	Retry              time.Duration
	ConfigRevision     func(context.Context) (string, error)
	ConfigPollInterval time.Duration
	// Wake ends a parked wait at once: the server moves the machine's config topic when its assignment is created,
	// changed or consented to. Nil leaves only the fallback timer.
	Wake <-chan struct{}
	// StartWake starts what feeds Wake. It is called once, the first time the supervisor parks, so a machine that
	// never has an assignment holds no extra wait until the server first says so.
	StartWake func(context.Context) error
	// WakeHealthy reports whether Wake is being fed (the machine-events wait succeeds). While it is not, a parked wait
	// lasts Retry, as before: a failing wait loop never makes a machine slower to see its assignment. Nil: healthy
	// when Wake is set.
	WakeHealthy func() bool
	// ParkedRetry is the first fallback wait while parked (no assignment, or a repository the server says is gone);
	// it doubles up to ParkedRetryMax. Zero picks 2 and 30 minutes.
	ParkedRetry    time.Duration
	ParkedRetryMax time.Duration
}

const (
	defaultParkedRetry    = 2 * time.Minute
	defaultParkedRetryMax = 30 * time.Minute
)

// Supervisor keeps config sync disabled while authorization is unavailable.
// It is safe to run as a required helper component: lack of
// assignment or current consent does not prevent unrelated helper operation,
// and no runtime (therefore no managed filesystem access) exists before a
// fresh credential is returned.
type Supervisor struct {
	credentials        CredentialSource
	factory            RuntimeFactory
	retry              time.Duration
	configRevision     func(context.Context) (string, error)
	configPollInterval time.Duration
	wake               <-chan struct{}
	startWake          func(context.Context) error
	wakeHealthy        func() bool
	parkedRetry        time.Duration
	parkedRetryMax     time.Duration

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan error
	active Runtime
}

func NewSupervisor(config SupervisorConfig) (*Supervisor, error) {
	if config.Credentials == nil || config.Factory == nil {
		return nil, ErrSupervisorInvalid
	}
	if config.Retry == 0 {
		config.Retry = 30 * time.Second
	}
	if config.Retry < time.Second || config.Retry > 5*time.Minute {
		return nil, ErrSupervisorInvalid
	}
	if config.ConfigPollInterval == 0 {
		config.ConfigPollInterval = time.Second
	}
	if config.ConfigPollInterval < 100*time.Millisecond || config.ConfigPollInterval > time.Minute {
		return nil, ErrSupervisorInvalid
	}
	if config.ParkedRetry == 0 {
		config.ParkedRetry = defaultParkedRetry
	}
	if config.ParkedRetryMax == 0 {
		config.ParkedRetryMax = max(defaultParkedRetryMax, config.ParkedRetry)
	}
	if config.ParkedRetry < 0 || config.ParkedRetryMax < config.ParkedRetry {
		return nil, ErrSupervisorInvalid
	}
	return &Supervisor{
		configRevision: config.ConfigRevision, configPollInterval: config.ConfigPollInterval, credentials: config.Credentials,
		factory: config.Factory, retry: config.Retry, wake: config.Wake, startWake: config.StartWake, wakeHealthy: config.WakeHealthy,
		parkedRetry: config.ParkedRetry, parkedRetryMax: config.ParkedRetryMax,
	}, nil
}

func (s *Supervisor) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	done := make(chan error, 1)
	s.done = done
	go func() {
		defer safego.Report()
		done <- s.run(runCtx)
		close(done)
	}()
	return nil
}

func (s *Supervisor) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done, s.active = nil, nil, nil
	s.mu.Unlock()
	s.credentials.InvalidateCredential()
	if cancel == nil {
		return nil
	}
	cancel()
	return awaitStopped(ctx, done)
}

// awaitStopped is the run's result. A result that is there wins over an expired ctx: the flush error it carries must not be
// replaced by ctx.Err() when both are ready.
func awaitStopped(ctx context.Context, done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
			return ctx.Err()
		}
	}
}

// parkedReason names why the supervisor waits for the config topic instead of retrying: no eligible assignment, or
// a repository the server says is gone. Neither is fixed by asking again every Retry (540 of 572 machines asked for
// a credential every 30 s and were refused, E2E 2026-12-08); both end with an owner action that moves the topic.
func parkedReason(err error) bool {
	return errors.Is(err, ErrNotAssigned) || errors.Is(err, ErrRepositoryUnreachable)
}

func (s *Supervisor) run(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	var failures configSyncFailureObservation
	var wake <-chan struct{} // the config topic, listened to only while parked
	wakeStarted := false
	parkedDelay := time.Duration(0)
	// park waits for the config topic, or for a fallback that doubles while the reason persists.
	park := func() bool {
		if ctx.Err() != nil {
			return false
		}
		if !wakeStarted && s.startWake != nil {
			wakeStarted = true
			if err := s.startWake(ctx); err != nil {
				failures.observe(ctx, "component_start", err)
			}
		}
		wake = s.wake
		if s.wake == nil || (s.wakeHealthy != nil && !s.wakeHealthy()) {
			timer.Reset(min(s.retry, s.parkedRetry))
			return true
		}
		parkedDelay = min(max(parkedDelay*2, s.parkedRetry), s.parkedRetryMax)
		timer.Reset(parkedDelay)
		return true
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		case <-wake:
			timer.Stop()
		}
		wake = nil

		configurationRevision := ""
		if s.configRevision != nil {
			var configErr error
			configurationRevision, configErr = s.configRevision(ctx)
			if configErr != nil {
				failures.observe(ctx, "reconciliation", configErr)
				if !resetSupervisorTimer(ctx, timer, s.retry) {
					return nil
				}
				continue
			}
		}
		credential, err := s.credentials.Credential(ctx)
		if errors.Is(err, ErrNotAssigned) {
			// The expected state of most machines: no failure record, no 30 s retry.
			s.credentials.InvalidateCredential()
			if !park() {
				return nil
			}
			continue
		}
		if err != nil || !validActivationCredential(credential) {
			if err != nil {
				failures.observe(ctx, "control_request", err)
			} else {
				failures.observe(ctx, "control_request", ErrCredentialInvalid)
			}
			s.credentials.InvalidateCredential()
			if !resetSupervisorTimer(ctx, timer, s.retry) {
				return nil
			}
			continue
		}
		activeCtx, cancelActive := context.WithCancel(ctx)
		runtime, err := s.factory(activeCtx, credential)
		if err != nil || runtime == nil {
			if err == nil {
				err = ErrSupervisorInvalid
			}
			failures.observe(ctx, "component_start", err)
			cancelActive()
			s.credentials.InvalidateCredential()
			if !resetSupervisorTimer(ctx, timer, s.retry) {
				return nil
			}
			continue
		}
		if err := runtime.Start(activeCtx); err != nil {
			cancelActive()
			shutdownErr := runtime.Shutdown(WithoutFinalFlush(context.WithoutCancel(ctx)))
			failures.observe(ctx, "component_start", errors.Join(err, shutdownErr))
			s.credentials.InvalidateCredential()
			// The engine reported repository_unreachable before failing; restarting it every Retry would only repeat
			// the refusal (credential, descriptor and repository-access requests each time).
			if parkedReason(err) {
				if !park() {
					return nil
				}
				continue
			}
			if !resetSupervisorTimer(ctx, timer, s.retry) {
				return nil
			}
			continue
		}
		parkedDelay = 0
		failures.recovered(ctx)
		s.mu.Lock()
		if s.cancel != nil {
			s.active = runtime
		}
		s.mu.Unlock()
		configChanged := make(chan error, 1)
		monitorDone := make(chan struct{})
		go func() {
			defer safego.Report()
			defer close(monitorDone)
			if s.configRevision == nil {
				return
			}
			ticker := time.NewTicker(s.configPollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-activeCtx.Done():
					return
				case <-ticker.C:
					revision, err := s.configRevision(activeCtx)
					if err != nil || revision != configurationRevision {
						if err == nil {
							err = ErrConfigurationChanged
						} else {
							failures.observe(activeCtx, "reconciliation", err)
						}
						configChanged <- err
						cancelActive()
						return
					}
				}
			}
		}()
		revalidate := time.NewTicker(s.retry)
		authorized := true
		var configurationErr error
		for authorized {
			select {
			case <-ctx.Done():
				authorized = false
			case configurationErr = <-configChanged:
				authorized = false
			case <-revalidate.C:
				revalidateCredential(s.credentials)
				current, credentialErr := s.credentials.Credential(activeCtx)
				authorized = credentialErr == nil && sameCredentialBinding(credential, current)
				if credentialErr != nil {
					failures.observe(activeCtx, "control_request", credentialErr)
				} else if !validActivationCredential(current) {
					failures.observe(activeCtx, "control_request", ErrCredentialInvalid)
				}
			}
		}
		revalidate.Stop()
		cancelActive()
		<-monitorDone
		if configurationErr == nil {
			select {
			case configurationErr = <-configChanged:
			default:
			}
		}
		s.mu.Lock()
		if s.active == runtime {
			s.active = nil
		}
		s.mu.Unlock()
		if ctx.Err() == nil && configurationErr == nil {
			s.credentials.InvalidateCredential()
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(WithoutFinalFlush(context.WithoutCancel(ctx)), 30*time.Second)
		shutdownErr := runtime.Shutdown(shutdownCtx)
		if ctx.Err() == nil && shutdownErr != nil {
			failures.observe(ctx, "component_shutdown", shutdownErr)
		}
		if ctx.Err() == nil && configurationErr != nil {
			if reporter, ok := runtime.(interface{ PauseConfiguration(context.Context, error) }); ok {
				reporter.PauseConfiguration(shutdownCtx, configurationErr)
			}
			s.credentials.InvalidateCredential()
		}
		shutdownCancel()
		if ctx.Err() != nil {
			return shutdownErr
		}
		if !resetSupervisorTimer(ctx, timer, s.retry) {
			return nil
		}
	}
}

func revalidateCredential(credentials CredentialSource) {
	if revalidator, ok := credentials.(interface{ RevalidateCredential() }); ok {
		revalidator.RevalidateCredential()
		return
	}
	credentials.InvalidateCredential()
}

func validActivationCredential(credential Credential) bool {
	return credential.Value != "" && credential.EnvironmentID != "" && credential.MachineID != "" &&
		credential.AssignmentID != "" && credential.WarningRevision != "" && !credential.ExpiresAt.IsZero()
}

func sameCredentialBinding(expected, current Credential) bool {
	return validActivationCredential(current) &&
		expected.EnvironmentID == current.EnvironmentID &&
		expected.MachineID == current.MachineID &&
		expected.MachineAlias == current.MachineAlias &&
		expected.AssignmentID == current.AssignmentID &&
		expected.AssignmentVersion == current.AssignmentVersion &&
		expected.WarningRevision == current.WarningRevision
}

func resetSupervisorTimer(ctx context.Context, timer *time.Timer, duration time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	timer.Reset(duration)
	return true
}

type noFinalFlushKey struct{}

func WithoutFinalFlush(ctx context.Context) context.Context {
	return context.WithValue(ctx, noFinalFlushKey{}, true)
}
func FinalFlushAllowed(ctx context.Context) bool {
	disabled, _ := ctx.Value(noFinalFlushKey{}).(bool)
	return !disabled
}
