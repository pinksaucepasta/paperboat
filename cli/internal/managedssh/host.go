package managedssh

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

var (
	ErrSSHHostInvalid = errors.New("managed SSH host service is invalid")
	ErrSSHHostStale   = errors.New("managed SSH host target generation is stale")
	// ErrSSHAccessRevoked refuses a stream whose CLI session lost access to this machine (Host.SetRevoked).
	ErrSSHAccessRevoked = errors.New("managed SSH access to this machine was revoked")
	// ErrSSHOwnerUntrusted refuses a stream while the login user has not signed in, so no account is trusted (Windows).
	ErrSSHOwnerUntrusted = errors.New("managed SSH on this machine waits for its Paperboat user to sign in with pb login")
	// ErrSSHSourceUnavailable ends a stream whose account's source address the machine guard could not add (macOS).
	ErrSSHSourceUnavailable = errors.New("the machine guard could not add the managed SSH source address")
	// ErrSSHSessionsOpen refuses retiring a host or source while SSH sessions it accepted are still open.
	ErrSSHSessionsOpen = errors.New("managed SSH sessions are still open")
)

type HostTarget struct {
	Generation   uint64
	SourceSHA256 string
	Port         uint16
	Readiness    SSHReadiness
}

// HostConfig has no session limit: like Tailscale and NetBird, the machine's own sshd (MaxStartups,
// MaxSessions) decides how many sessions it takes (user decision 2026-10-26).
type HostConfig struct {
	ProbeTimeout time.Duration
	DialTimeout  time.Duration
	// Audit records the sessions the host serves, refuses and ends (F5-12). Optional.
	Audit SessionAudit
	// LoginDenied: when LoginDenied(user) is true for the OS user a stream logs in as (WithLoginUser), the machine's
	// sshd refuses that user (macOS Remote Login restricted to other users), so the stream is refused with the reason
	// instead of failing as a bare "Connection closed". A stream that names no user is never refused here: sshd decides.
	LoginDenied func(user string) bool
	// Sources has the bridge's source address on this computer while a session uses it (macOS); nil: all of 127/8 routes.
	Sources *SourceKeeper
}

// Host owns the bounded runtime boundary between an authorized Paperboat SSH
// stream and the machine's existing loopback sshd.
type Host struct {
	mu             sync.RWMutex
	config         HostConfig
	target         HostTarget
	active         map[uint64]int
	activeBySource map[string]int
	retired        bool
	disabled       bool
	flows          map[*hostFlow]struct{}
	changed        chan struct{}
	loginDenied    *loginDenied
	// revoked are the (account, CLI session) peers whose certificates this machine refuses (SetRevoked).
	revoked map[revokedPeer]struct{}
	// ownerUntrusted: no administrator trusted an account here yet, so sshd would refuse every certificate.
	ownerUntrusted bool
	// turnedOn counts how often the policy turned SSH on; refreshed is the count the applied revoked list and keys were
	// asked under. While they differ nobody is admitted. refreshing is closed when the refresh TurnOn waits for has ended.
	turnedOn, refreshed uint64
	refreshing          chan struct{}
}

// refreshWait bounds how long a stream waits for the refresh after SSH was turned on.
const refreshWait = 10 * time.Second

type revokedPeer struct{ account, session string }

// SetAudit installs the audit for a Host built before its queue exists (the carrier's). Call it before the
// host serves a stream.
func (h *Host) SetAudit(audit SessionAudit) { h.config.Audit = audit }

type hostFlow struct {
	cancel context.CancelFunc
	peer   revokedPeer
	// revoked is set when Disable cancels the flow, so the session ends as revoked, not closed.
	revoked atomic.Bool
}

func NewHost(config HostConfig) (*Host, error) {
	if config.ProbeTimeout <= 0 || config.ProbeTimeout > 30*time.Second || config.DialTimeout <= 0 || config.DialTimeout > 30*time.Second {
		return nil, ErrSSHHostInvalid
	}
	return &Host{config: config, active: make(map[uint64]int), activeBySource: make(map[string]int), flows: make(map[*hostFlow]struct{}), loginDenied: &loginDenied{}}, nil
}

// ReconcileTarget proves listener readiness for a source-less target. Callers
// that know the installed runtime identity should use ReconcileSourceTarget.
func (h *Host) ReconcileTarget(ctx context.Context, generation uint64, port uint16) (HostTarget, error) {
	return h.ReconcileSourceTarget(ctx, generation, port, "")
}

// ReconcileSourceTarget associates a worker epoch with the immutable runtime
// source whose installed SSH wrapper it can keep using across worker restarts.
// Equal-epoch replay must preserve the source SHA-256; its port follows `pb config set ssh-target-port`.
func (h *Host) ReconcileSourceTarget(ctx context.Context, generation uint64, port uint16, sourceSHA256 string) (HostTarget, error) {
	if h == nil || ctx == nil || generation == 0 || port == 0 || sourceSHA256 != "" && !validSourceSHA256(sourceSHA256) {
		return HostTarget{}, ErrSSHHostInvalid
	}
	h.mu.RLock()
	current := h.target
	retired := h.retired || h.disabled
	h.mu.RUnlock()
	if retired {
		return HostTarget{}, ErrSSHHostStale
	}
	if current.Generation > generation || current.Generation == generation && current.SourceSHA256 != sourceSHA256 {
		return HostTarget{}, ErrSSHHostStale
	}
	if current.Generation == generation && current.Port == port {
		return current, nil
	}
	readiness, err := ProbeLoopbackSSH(ctx, port, h.config.ProbeTimeout)
	if err != nil {
		return HostTarget{}, err
	}
	next := HostTarget{Generation: generation, SourceSHA256: sourceSHA256, Port: port, Readiness: readiness}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired || h.disabled {
		return HostTarget{}, ErrSSHHostStale
	}
	if h.target.Generation > generation || h.target.Generation == generation && h.target.SourceSHA256 != sourceSHA256 {
		return HostTarget{}, ErrSSHHostStale
	}
	if h.target.Generation == generation && h.target.Port == port {
		return h.target, nil
	}
	h.target = next
	return next, nil
}

// BridgeOnly reports whether the bridge reaches sshd only from wire.LoopbackSources, so sshd can refuse managed
// certificates from every other address. It does not where sshd answers only on ::1, or on a Mac whose machine guard
// does not answer (dialSSHD then connects from 127.0.0.1).
func (h *Host) BridgeOnly() bool {
	target, ok := h.Target()
	return ok && target.Readiness.Target.Host == "127.0.0.1" &&
		(h.config.Sources == nil || h.config.Sources.Available(context.Background()))
}

// SourceBindable reports whether this computer can connect from the loopback address.
func SourceBindable(source netip.Addr) bool {
	listener, err := net.Listen("tcp", net.JoinHostPort(source.String(), "0"))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

func validSourceSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b < '0' || b > '9' && b < 'a' || b > 'f' {
			return false
		}
	}
	return true
}

func (h *Host) Target() (HostTarget, bool) {
	if h == nil {
		return HostTarget{}, false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.target, h.target.Generation != 0 && !h.retired && !h.disabled
}

// OpenStreams is the number of SSH bridges open now, across every source.
func (h *Host) OpenStreams() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.flows)
}

// Retire fences new bridges only once every accepted connection has finished.
// A busy result leaves admission open and never interrupts an existing SSH flow.
func (h *Host) Retire() error {
	if h == nil {
		return ErrSSHHostInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.active) != 0 {
		return ErrSSHSessionsOpen
	}
	h.retired = true
	return nil
}

// ResumeAdmissions restores the same carrier after an aborted native replacement.
func (h *Host) ResumeAdmissions() error {
	if h == nil {
		return ErrSSHHostInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retired = false
	return nil
}

// Disable revokes accepted SSH bridges and waits for their resources to close.
// This explicit capability change is separate from update retirement, which
// must never cancel a user's existing SSH connection.
func (h *Host) Disable(ctx context.Context) error {
	if h == nil || ctx == nil {
		return ErrSSHHostInvalid
	}
	h.mu.Lock()
	h.disabled = true
	h.endRefreshLocked()
	for flow := range h.flows {
		flow.revoked.Store(true)
		flow.cancel()
	}
	h.mu.Unlock()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		h.mu.RLock()
		empty := len(h.flows) == 0
		h.mu.RUnlock()
		if empty {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// SetRevoked replaces the revoked certificate key IDs of this machine ("paperboat:<account>:<session>:<machine>",
// the server's revoked list): a stream from such an (account, CLI session) is refused before sshd, and its open
// sessions end now. sshd checks only at login, and every managed certificate is bound to this bridge's loopback
// connection (source-address), so this check is the revocation on every OS; Windows' sshd also reads them as a KRL.
// Like Teleport's LockWatcher (~/ref/teleport lib/services/watcher.go) it touches no other user's session.
func (h *Host) SetRevoked(keyIDs []string) {
	if h == nil {
		return
	}
	revoked := make(map[revokedPeer]struct{}, len(keyIDs))
	for _, id := range keyIDs {
		parts := strings.Split(id, ":")
		if len(parts) == 4 && parts[0] == "paperboat" && parts[1] != "" && parts[2] != "" {
			revoked[revokedPeer{account: parts[1], session: parts[2]}] = struct{}{}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.revoked = revoked
	for flow := range h.flows {
		if _, ok := revoked[flow.peer]; ok && flow.peer.session != "" {
			flow.revoked.Store(true)
			flow.cancel()
		}
	}
}

// SetOwnerUntrusted tells the host whether Paperboat's service refused the CA set for want of a trusted account
// (Windows): while it does, streams are refused with the one command that fixes it instead of sshd's bare refusal.
func (h *Host) SetOwnerUntrusted(untrusted bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ownerUntrusted = untrusted
}

// Enable restores admission after the current worker applies an enabled policy.
// An in-progress native retirement fence remains closed.
func (h *Host) Enable() error {
	if h == nil {
		return ErrSSHHostInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disabled = false
	return nil
}

// TurnOn is Enable after the policy had SSH off: access may have changed meanwhile, so nobody is admitted until the
// revoked list and the keys were asked for again (RefreshEnded). AwaitTarget waits for that.
func (h *Host) TurnOn() error {
	if h == nil {
		return ErrSSHHostInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disabled = false
	h.turnedOn++
	if h.refreshing == nil {
		h.refreshing = make(chan struct{})
	}
	return nil
}

// RefreshEpoch is what a refresh starting now passes to RefreshEnded: one that began before SSH was turned on again
// does not count.
func (h *Host) RefreshEpoch() uint64 {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.turnedOn
}

// RefreshEnded ends the wait of AwaitTarget; applied: the current revoked list and keys are in place.
func (h *Host) RefreshEnded(epoch uint64, applied bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if epoch != h.turnedOn {
		return
	}
	if applied {
		h.refreshed = epoch
	}
	h.endRefreshLocked()
}

func (h *Host) endRefreshLocked() {
	if h.refreshing != nil {
		close(h.refreshing)
		h.refreshing = nil
	}
}

// NeedsRefresh reports that SSH was turned on and no refresh has been applied since.
func (h *Host) NeedsRefresh() bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.refreshed != h.turnedOn
}

// AwaitTarget is Target for a stream to serve: right after SSH was turned on it waits, bounded, for the first refresh.
func (h *Host) AwaitTarget(ctx context.Context) (HostTarget, bool) {
	if h == nil {
		return HostTarget{}, false
	}
	h.mu.RLock()
	refreshing := h.refreshing
	h.mu.RUnlock()
	if refreshing != nil {
		timer := time.NewTimer(refreshWait)
		defer timer.Stop()
		select {
		case <-refreshing:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	target, ok := h.Target()
	return target, ok && !h.NeedsRefresh()
}

// CheckSourceRetirement proves an old installed source has no accepted SSH
// bridges. A source cannot retire while it is still the current target, even
// when admission is disabled or no streams are active. An unknown current
// source also fails closed because there is no proof that it is noncurrent.
func (h *Host) CheckSourceRetirement(sourceSHA256 string) error {
	if h == nil || !validSourceSHA256(sourceSHA256) {
		return ErrSSHHostInvalid
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.target.SourceSHA256 == "" || h.target.SourceSHA256 == sourceSHA256 {
		return ErrSSHHostStale
	}
	if h.activeBySource[sourceSHA256] != 0 {
		return ErrSSHSessionsOpen
	}
	return nil
}

func (h *Host) Serve(ctx context.Context, generation uint64, stream io.ReadWriteCloser) (BridgeResult, error) {
	if h == nil || ctx == nil || generation == 0 || stream == nil {
		return BridgeResult{}, ErrSSHHostInvalid
	}
	h.mu.Lock()
	target := h.target
	if h.retired || h.disabled || h.refreshed != h.turnedOn || target.Generation == 0 || target.Generation != generation {
		h.mu.Unlock()
		h.Refused(ctx, stream, generation, RefusedNotSetUp)
		return BridgeResult{}, ErrSSHHostStale
	}
	peer, _ := peerFrom(ctx)
	key := revokedPeer{account: peer.AccountID, session: peer.EndpointID}
	if _, revoked := h.revoked[key]; revoked && key.session != "" {
		h.mu.Unlock()
		h.Refused(ctx, stream, generation, RefusedNoAccess)
		return BridgeResult{}, ErrSSHAccessRevoked
	}
	if h.ownerUntrusted {
		h.mu.Unlock()
		h.refuse(ctx, stream, generation, RefusedOwnerUntrusted, RefusedNotSetUp)
		return BridgeResult{}, ErrSSHOwnerUntrusted
	}
	if user := loginUserFrom(ctx); user != "" && h.config.LoginDenied != nil && h.loginDenied.get(user, h.config.LoginDenied) {
		h.mu.Unlock()
		h.refuse(ctx, stream, generation, RefusedLoginNotAllowed+":"+user, RefusedLoginNotAllowed)
		return BridgeResult{}, ErrSSHLoginNotAllowed
	}
	h.active[generation]++
	h.activeBySource[target.SourceSHA256]++
	bridgeCtx, cancel := context.WithCancel(ctx)
	flow := &hostFlow{cancel: cancel, peer: key}
	h.flows[flow] = struct{}{}
	h.mu.Unlock()
	defer func() {
		cancel()
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.flows, flow)
		if h.changed != nil {
			close(h.changed)
			h.changed = make(chan struct{})
		}
		h.active[generation]--
		if h.active[generation] == 0 {
			delete(h.active, generation)
		}
		h.activeBySource[target.SourceSHA256]--
		if h.activeBySource[target.SourceSHA256] == 0 {
			delete(h.activeBySource, target.SourceSHA256)
		}
	}()
	answer := &answerStream{ReadWriteCloser: stream, reason: func() string {
		switch {
		case flow.revoked.Load():
			return RefusedNoAccess
		case bridgeCtx.Err() != nil:
			return RefusedInterrupted
		}
		return RefusedServerClosed
	}}
	sessionID, peer, audited, err := h.begin(ctx, generation)
	if err != nil {
		answer.refuse(RefusedUnavailable)
		return BridgeResult{}, err
	}
	loopback := target.Readiness.Target
	loopback.Source = wire.LoopbackSource(peer.AccountID)
	var result BridgeResult
	release, bridgeErr := h.holdSource(bridgeCtx, loopback)
	if bridgeErr == nil {
		result, bridgeErr = BridgeSSH(bridgeCtx, answer, loopback, h.config.DialTimeout)
		release()
	}
	if errors.Is(bridgeErr, ErrSSHSourceUnavailable) {
		answer.refuse(RefusedUnavailable)
	} else if errors.Is(bridgeErr, ErrSSHTargetUnavailable) {
		answer.refuse(RefusedServerUnreachable)
	} else if bridgeCtx.Err() != nil {
		// Cut short before sshd answered (Disable, a revocation, the caller gone): a client that does not read must not
		// hold that up, as when the bridge closes the stream itself.
		answer.refuseWithin(answer.reason(), closeRefusalWait)
	} else if bridgeErr != nil {
		answer.refuse(answer.reason()) // nothing to do when the bridge already answered or closed the stream
	}
	if audited {
		h.end(peer, generation, sessionID, sessionOutcome(flow, bridgeCtx, bridgeErr), result)
	}
	return result, bridgeErr
}

// holdSource has the target's source address on this computer until release. A guard that answers but cannot add it ends
// the stream: sshd takes managed certificates only from that address then (BridgeOnly). With no guard at all dialSSHD
// connects from 127.0.0.1 and says so.
func (h *Host) holdSource(ctx context.Context, target LoopbackTarget) (release func(), err error) {
	if h.config.Sources == nil || target.Host != "127.0.0.1" {
		return func() {}, nil
	}
	holdCtx, cancel := context.WithTimeout(ctx, h.config.DialTimeout)
	defer cancel()
	if release, err = h.config.Sources.Hold(holdCtx, target.Source); err == nil {
		return release, nil
	}
	if ctx.Err() != nil {
		return nil, managedSSHContextError(ctx)
	}
	if !h.config.Sources.Available(ctx) {
		return func() {}, nil
	}
	diagnosticlog.TryWarn("managed SSH refused a session: the machine guard could not add its source address; run pb doctor", "source", target.Source.String(), "error", err)
	return nil, managedSSHFailure("target_connect", ErrSSHSourceUnavailable, err)
}

// sessionOutcome says how a served session ended: revoked when Disable cut it, closed when it ran to its end or
// its caller went away, failed when the bridge broke.
func sessionOutcome(flow *hostFlow, bridgeCtx context.Context, bridgeErr error) string {
	switch {
	case flow.revoked.Load():
		return EndedRevoked
	case bridgeErr == nil || bridgeCtx.Err() != nil:
		return EndedClosed
	default:
		return EndedFailed
	}
}
