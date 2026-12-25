//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
)

type managedSSHKeyReconciler struct {
	// host refuses the revoked certificates' sessions in its bridge (managedssh.Host.SetRevoked).
	host   *managedssh.Host
	client managedSSHControlClient
	// caSets verifies the server-signed CA set before any of it is used and refuses an older one than was applied.
	caSets           *managedSSHCASets
	identity         managedSSHIdentitySource
	registration     runtimeidentity.Registration
	workerGeneration uint64
	publicKeys       []string
	// readPublicKeys re-reads the host's SSH public keys. While the server refuses them as another
	// machine's, a changed set (the owner regenerated them) is published at the next tick.
	readPublicKeys func() ([]string, error)
	// watchHostKeys signals changes to the host key files (nil: poll them every interval). While the watch
	// is open the files are re-read on a signal, and otherwise only at the fallback; a watch that cannot be
	// opened, or ends, leaves the poll in charge and is opened again at the next interval.
	watchHostKeys func(context.Context) (<-chan struct{}, error)
	keyWatch      <-chan struct{}
	keyWatchLost  bool
	refusedAt     time.Time
	refusals      atomic.Uint32 // consecutive refusals of the host keys as another machine's: sets the next retry (inUseDelay)
	// keyChanges counts host-key sets re-read after start. The server keeps one set per observation
	// generation, so each changed set is observed under its own generation (observationGeneration).
	keyChanges   uint64
	home         string
	ownerUID     uint32
	interval     time.Duration
	timeout      time.Duration
	events       *machineevents.Subscription
	sequence     atomic.Uint64
	ready        atomic.Bool
	applied      *managedSSHCASet // the set the key file trusts now (run goroutine only)
	untrustedSet *managedSSHCASet // the set paperboatd refused for want of a trusted owner (run goroutine only)
	hostKeyInUse atomic.Bool

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *managedSSHKeyReconciler) Start(ctx context.Context) error {
	if ctx == nil || s.client == nil || s.caSets == nil || s.identity == nil || s.registration.MachineID == "" || s.registration.InstallationGeneration < 1 || s.workerGeneration == 0 || len(s.publicKeys) == 0 || s.home == "" || s.interval <= 0 || s.timeout <= 0 {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return errors.New("managed SSH key reconciliation is already running")
	}
	initialCtx, initialCancel := context.WithTimeout(ctx, s.timeout)
	err := s.reconcile(initialCtx)
	initialCancel()
	if ctx.Err() != nil {
		return errors.Join(ErrManagedSSHUnavailable, ctx.Err(), err)
	}
	if err != nil {
		var unavailable *managedSSHAuthorityUnavailable
		var inUse *managedSSHHostKeyInUse
		switch {
		case errors.As(err, &inUse):
			// Everything except managed SSH keeps working; the owner regenerates this machine's keys.
			slog.Warn("managed SSH disabled: this machine's SSH host keys are already another machine's; regenerate them, then run pb repair")
		case errors.Is(err, adminapi.ErrOwnerUntrusted):
			// Logged by noteOwnerTrust; the worker offers the set again until an administrator trusts an account.
		case !errors.As(err, &unavailable):
			return errors.Join(ErrManagedSSHUnavailable, err)
		default:
			slog.Warn("managed SSH authority unavailable at startup; managed keys removed, retrying")
		}
	}
	workerCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	s.openKeyWatch(workerCtx)
	go s.run(workerCtx, s.done, err == nil)
	return nil
}

// firstPublishRetries are the retries, about 1, 2 and 4 s apart, of a machine whose host keys the server has never accepted:
// nobody can pb ssh to it until then.
const firstPublishRetries = 3

// run re-reads the host keys every interval (a local read) and asks the server when they changed (C066:
// the server must hold regenerated keys as pending for trust-host), when a key change is published
// (machine_access), after a failure, every interval while change delivery is down, and otherwise every
// managedSSHKeyFallback (PR-03).
func (s *managedSSHKeyReconciler) run(ctx context.Context, done chan<- struct{}, accepted bool) {
	defer safego.Report()
	defer close(done)
	failed, early := !accepted, 0
	last := time.Now()
	for {
		interval := s.interval
		if !accepted && early < firstPublishRetries {
			interval = min(interval, backoff.Retry(early+1, time.Second, 4*time.Second))
			early++
		}
		timer := time.NewTimer(interval)
		published, keysSignalled := false, false
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.events.Changed():
			timer.Stop()
			published = true
		case _, open := <-s.keyWatch:
			timer.Stop()
			keysSignalled = true
			if !open {
				s.keyWatch = nil
			}
		case <-timer.C:
			// Keys changed while no watch was open are caught by the read this opens it with.
			keysSignalled = s.keyWatch == nil && s.openKeyWatch(ctx)
			published = s.untrustedSet != nil && s.ownerTrusted()
		}
		s.followBridgeSources()
		now := time.Now()
		if !s.reconcileDue(now, last, failed, published, keysSignalled) {
			continue
		}
		reconcileCtx, cancel := context.WithTimeout(ctx, s.timeout)
		err := s.reconcile(reconcileCtx)
		cancel()
		last = now
		// An unreachable authority keeps the last verified keys (reconcile); an explicit refusal
		// removed them.
		accepted = accepted || err == nil
		// Waiting for an administrator is not a failure: no server request repeats until the owner is trusted.
		if failed = err != nil && !errors.Is(err, adminapi.ErrOwnerUntrusted); failed {
			slog.Warn("managed SSH authority refresh failed", "error", err)
		}
	}
}

func (s *managedSSHKeyReconciler) reconcile(ctx context.Context) error {
	s.ready.Store(false)
	epoch := s.host.RefreshEpoch()
	sequence := s.sequence.Add(1)
	suffix := s.registration.MachineID + "-" + strconv.FormatUint(uint64(s.registration.InstallationGeneration), 10) + "-" + strconv.FormatUint(s.workerGeneration, 10) + "-refresh-" + strconv.FormatUint(sequence, 10)
	keys, active, err := reconcileManagedSSHAuthorityWithOperations(ctx, s.client, s.identity, s.registration, s.observationGeneration(), s.publicKeys, "managed-ssh-observe-"+suffix, "managed-ssh-keys-"+suffix)
	var set *managedSSHCASet // nil: the host keys are neither active nor pending, so no CA is trusted
	if err == nil && keys.Signed != "" {
		set, err = s.caSets.accept(ctx, keys.Signed, s.registration)
	}
	s.hostKeyInUse.Store(hostKeysInUseElsewhere(err))
	if s.hostKeyInUse.Load() {
		s.refusedAt = time.Now()
		s.refusals.Add(1)
	} else {
		s.refusals.Store(0)
	}
	if err != nil {
		// Paperboat unreachable: the last verified keys stay until a revocation the host receives, as
		// the peer network does (user decision "offline until revoked", F5-08). An explicit answer
		// (refused, revoked, host keys in use, invalid) still removes them. A set older than the recorded one, or a
		// worker that stops, says nothing about the keys another worker has written.
		if !s.hostKeyInUse.Load() && (retryableManagedSSHAuthorityError(err) || errors.Is(err, auth.ErrCASetStale) || ctx.Err() != nil) {
			return &managedSSHAuthorityUnavailable{cause: err}
		}
		s.host.RefreshEnded(epoch, false)
		s.applied = nil
		cleanupErr := s.writeKeys(ctx, nil)
		if cleanupErr == nil && s.hostKeyInUse.Load() {
			return &managedSSHHostKeyInUse{cause: err}
		}
		return errors.Join(err, cleanupErr)
	}
	// Not active (pending): the keys are the server's current client keys, kept so trust-host works at once.
	var revoked []string
	if set != nil {
		revoked = set.RevokedKeyIDs
	}
	s.host.SetRevoked(revoked)
	if set != nil {
		set.bridgeOnly = s.host.BridgeOnly()
	}
	s.applied = nil
	if err = s.writeKeys(ctx, set); err == nil {
		s.applied = set
	}
	s.noteOwnerTrust(err, set)
	if err == nil || errors.Is(err, adminapi.ErrOwnerUntrusted) { // an untrusted owner is refused by name (Host.Serve)
		s.host.RefreshEnded(epoch, true)
	}
	if managedSSHServiceBusy(err) || errors.Is(err, auth.ErrCASetStale) {
		// Paperboat's service is restarting or busy, or another worker has newer keys: the files stay; asking again is enough.
		err = &managedSSHAuthorityUnavailable{cause: err}
	}
	s.ready.Store(err == nil && active)
	return err
}

// reconcileAuthorizedKeys is reconcilePlatformAuthorizedKeys; tests answer for paperboatd.
var reconcileAuthorizedKeys = reconcilePlatformAuthorizedKeys

// writeKeys makes set the managed keys (nil: none) under the lock all workers of the machine share.
func (s *managedSSHKeyReconciler) writeKeys(ctx context.Context, set *managedSSHCASet) error {
	return s.caSets.replace(ctx, set, func() error {
		_, err := reconcileAuthorizedKeys(s.home, s.ownerUID, set)
		return err
	})
}

// followBridgeSources rewrites the trusted CAs' lines, without asking the server, when the addresses the bridge connects
// to sshd from have changed since: on a Mac the machine guard's aliases can come back after a restart, or go missing.
func (s *managedSSHKeyReconciler) followBridgeSources() {
	if s.applied == nil || s.applied.bridgeOnly == s.host.BridgeOnly() {
		return
	}
	s.applied.bridgeOnly = !s.applied.bridgeOnly
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	if err := s.writeKeys(ctx, s.applied); err != nil {
		s.applied.bridgeOnly = !s.applied.bridgeOnly // offered again at the next tick
		slog.Warn("managed SSH trust could not follow the bridge's source addresses", "error", err)
	}
}

// noteOwnerTrust records whether paperboatd refused the set because no account is trusted on this computer yet
// (Windows: the login user has not signed in through pb login). That refusal changes no file: the set is kept and
// offered again locally (ownerTrusted) until pb login pins the account, and the bridge refuses pb ssh meanwhile.
func (s *managedSSHKeyReconciler) noteOwnerTrust(err error, set *managedSSHCASet) {
	if managedSSHServiceBusy(err) {
		return // says nothing about the owner
	}
	untrusted := errors.Is(err, adminapi.ErrOwnerUntrusted)
	if untrusted && s.untrustedSet == nil {
		slog.Warn("managed SSH waits for this computer's login user to sign in with pb login")
	}
	s.untrustedSet = nil
	if untrusted {
		s.untrustedSet = set
	}
	s.host.SetOwnerUntrusted(untrusted)
}

// ownerTrusted offers the kept set to paperboatd again (a local call, no server request) and reports whether the
// owner is trusted now, so the next pass asks the server for the current set.
func (s *managedSSHKeyReconciler) ownerTrusted() bool {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	err := s.writeKeys(ctx, s.untrustedSet)
	return !errors.Is(err, adminapi.ErrOwnerUntrusted) && !managedSSHServiceBusy(err)
}

// managedSSHServiceBusy is paperboatd not answering or answering that it is busy (CodeUnavailable).
func managedSSHServiceBusy(err error) bool {
	var answer *adminapi.Error
	return errors.Is(err, adminapi.ErrUnavailable) || errors.As(err, &answer) && answer.Code == adminapi.CodeUnavailable
}

func (s *managedSSHKeyReconciler) Shutdown(ctx context.Context) error {
	s.ready.Store(false)
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	// The last verified keys stay across a restart (F5-08); turning managed SSH off removes them
	// (managedSSHService.cleanupPersisted).
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Only availability failures may keep initial reconciliation alive, and they keep the last verified
// keys. Explicit authentication/authorization rejection and invalid local or protocol state fail
// startup and remove them.
type managedSSHAuthorityUnavailable struct{ cause error }

func (e *managedSSHAuthorityUnavailable) Error() string {
	return "managed SSH authority is temporarily unavailable"
}
func (e *managedSSHAuthorityUnavailable) Unwrap() error { return e.cause }
func retryableManagedSSHAuthorityError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, clientapi.ErrUnauthenticated) {
		return false
	}
	var response *clientapi.APIError
	if errors.As(err, &response) {
		// Over the key cap is the account's size, not a revocation: emptying authorized_keys locked every
		// client out of this host whenever another machine enrolled (prod canary, 2026-11-13).
		capacity := response.Status == http.StatusConflict && response.Code == "managed_ssh_key_capacity"
		return capacity || response.Status == http.StatusRequestTimeout || response.Status == http.StatusTooManyRequests || response.Status >= 500 && response.Status <= 599
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// Any network failure: a refused or timed-out connect (*net.OpError), a failed lookup (*net.DNSError), an HTTP client
	// timeout (*url.Error). Paperboat unreachable keeps the last verified keys until a revocation the host receives (F5-08);
	// only an explicit answer removes them. Matching *net.OpError alone dropped them on a lookup failure.
	var network net.Error
	return errors.As(err, &network)
}

func (s *managedSSHKeyReconciler) CapabilityHealth() health.Capability {
	if s.ready.Load() {
		return health.Capability{State: health.Ready}
	}
	if s.hostKeyInUse.Load() {
		return health.Capability{State: health.Unavailable, Reason: managedSSHHostKeyInUseCode, RetryAfterMs: uint64(s.inUseDelay() / time.Millisecond)}
	}
	return health.Capability{State: health.Unavailable, Reason: "authority_unavailable", RetryAfterMs: uint64(s.interval / time.Millisecond)}
}

// managedSSHHostKeyInUseCode is the server's refusal of host keys another machine already uses (a
// cloned VM or container image, or the live record of this same computer before its reset or reinstall
// replaces it). Asking again changes nothing for a clone, but the same computer enrolled again is
// accepted as soon as its old record is removed, so the first retry comes quickly and each later one
// waits twice as long, up to managedSSHHostKeyInUseRetry (a cloned machine ends up asking rarely).
const managedSSHHostKeyInUseCode = "ssh_host_key_in_use"

const (
	managedSSHHostKeyInUseFirstRetry = 30 * time.Second
	managedSSHHostKeyInUseRetry      = 10 * time.Minute
)

// inUseDelay is how long after a refusal the host keys are asked for again: 30 s after the first, doubling
// per consecutive refusal.
func (s *managedSSHKeyReconciler) inUseDelay() time.Duration {
	delay := managedSSHHostKeyInUseFirstRetry
	for refused := s.refusals.Load(); refused > 1 && delay < managedSSHHostKeyInUseRetry; refused-- {
		delay *= 2
	}
	return min(delay, managedSSHHostKeyInUseRetry)
}

type managedSSHHostKeyInUse struct{ cause error }

func (e *managedSSHHostKeyInUse) Error() string {
	return "this machine's SSH host keys are already another machine's"
}
func (e *managedSSHHostKeyInUse) Unwrap() error { return e.cause }

func hostKeysInUseElsewhere(err error) bool {
	var response *clientapi.APIError
	return errors.As(err, &response) && response.Status == http.StatusConflict && response.Code == managedSSHHostKeyInUseCode
}

// managedSSHKeyFallback is how often a host still asks for its keys while key changes are delivered. A
// key also leaves the set without a write when its CLI session goes unused past the active window
// (days), so this bounds how late such a key is removed.
const managedSSHKeyFallback = machineevents.DefaultFallbackInterval

// observationGeneration is the worker generation for the keys read at start and, after the host keys
// changed, a value no worker generation reaches (boot generations count worker starts, far below 2^20),
// so the changed set is a new observation instead of a conflict with the first one (C066).
func (s *managedSSHKeyReconciler) observationGeneration() uint64 {
	if s.keyChanges == 0 {
		return s.workerGeneration
	}
	return s.workerGeneration<<20 | s.keyChanges
}

// reconcileDue reports whether this wake-up asks the server. Changed host keys on disk always do; they are read
// when the watch signalled, at the fallback, and every wake-up while no watch is open.
// Refused host keys are asked for again after inUseDelay, or at once when a key change is published for this machine
// (the server publishes one when it removes the record that held the keys).
func (s *managedSSHKeyReconciler) reconcileDue(now, last time.Time, failed, published, keysSignalled bool) bool {
	if s.readPublicKeys != nil && (keysSignalled || s.keyWatch == nil || now.Sub(last) >= managedSSHKeyFallback) {
		if keys, err := s.readPublicKeys(); err == nil && len(keys) > 0 && !slices.Equal(keys, s.publicKeys) {
			s.publicKeys = keys
			s.keyChanges++
			return true
		}
	}
	if s.hostKeyInUse.Load() {
		return published || now.Sub(s.refusedAt) >= s.inUseDelay()
	}
	return published || failed || !s.events.Healthy() || now.Sub(last) >= managedSSHKeyFallback
}

// openKeyWatch opens the host key watch when one is configured and none is open; it reports whether it opened one.
// A failure is logged once, not at every interval it is retried.
func (s *managedSSHKeyReconciler) openKeyWatch(ctx context.Context) bool {
	if s.watchHostKeys == nil || s.keyWatch != nil {
		return false
	}
	changes, err := s.watchHostKeys(ctx)
	if err != nil {
		if !s.keyWatchLost {
			slog.Warn("SSH host key watch unavailable; polling the key files instead", "error", err)
			s.keyWatchLost = true
		}
		return false
	}
	s.keyWatch, s.keyWatchLost = changes, false
	return true
}
