package tunnellease

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

var (
	ErrKeeperInvalid = errors.New("invalid temporary tunnel keeper")
	// ErrLeasePermanent: the tunnel was made lasting, so it has no lease any more and is served without an owner.
	ErrLeasePermanent = errors.New("the temporary tunnel was made permanent")
)

// LeaseTerm is how long a lease runs, and its tunnel's generation.
type LeaseTerm struct {
	Generation    int64
	LeaseDeadline time.Time
	UserDeadline  *time.Time
}

// LeaseKeeping is what the machine asks the server about a lease it holds. Every method honors ctx.
type LeaseKeeping interface {
	RenewLease(ctx context.Context, tunnelID, ownerSessionID string) (LeaseTerm, error)
	// EndLease ends the tunnel. Ending one that already ended succeeds.
	EndLease(ctx context.Context, tunnelID string, generation int64, idempotencyKey string) error
}

type KeeperConfig struct {
	MachineID              string
	InstallationGeneration int64
	// BootID names this start of the daemon; an on-demand tunnel belongs to one start.
	BootID     string
	Leases     LeaseKeeping
	Owners     *RuntimeOwnerSessionRegistry
	RunContext context.Context
	Store      *BackgroundStore
	// OSBootID identifies this boot of the machine: a command's tunnel is resumed only within it.
	OSBootID string
	// IsBackground reports whether a command handed its owner session to the daemon.
	IsBackground func(ownerSessionID string) bool
	// Dropped, when set, is told a temporary tunnel of this machine ended, so what was captured and stored for it goes too.
	Dropped func(tunnelID string)
	Now     func() time.Time
}

// Keeper holds the machine's temporary tunnels open. Which ones there are comes with the machine's list of tunnels
// (Sync). While a tunnel's owner runs here, the keeper renews its lease; when the owner ends, it ends the tunnel. It
// serves nothing itself: EngineTunnels serves a temporary tunnel, like any other, while the keeper holds it.
//
// A restart of the daemon (an update, a crash) ends no tunnel: the next start finds it in the list again. The owner of a
// background one is then the daemon itself (BackgroundStore); a foreground one waits until its command has reattached
// (owner_lease_handover.go). After a reboot neither is resumed.
type Keeper struct {
	config  KeeperConfig
	ctx     context.Context
	cancel  context.CancelFunc
	changed chan struct{}
	running sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	held     map[string]*heldLease
	recorded map[string]BackgroundRecord // by the previous start, not held yet
	waiting  map[string]bool             // tunnels whose owner is not here, logged once
}

// LeasedTunnel is one temporary tunnel of the machine's list.
type LeasedTunnel struct {
	Lease  runtimewire.TunnelLease
	Target LeaseTarget
}

type heldLease struct {
	tunnelID, ownerSessionID, ownerSessionKind string
	target                                     LeaseTarget
	lazy                                       *LazyLifecycle
	release                                    context.CancelFunc
	renewNow                                   chan struct{}

	mu     sync.Mutex
	term   LeaseTerm
	record BackgroundRecord
	ended  bool
}

func NewKeeper(config KeeperConfig) (*Keeper, error) {
	if !validLeaseID(config.MachineID) || config.Leases == nil || config.Owners == nil || config.RunContext == nil || config.Store == nil || config.OSBootID == "" {
		return nil, ErrKeeperInvalid
	}
	if config.Now == nil {
		config.Now = func() time.Time { return serverclock.Now().UTC() }
	}
	ctx, cancel := context.WithCancel(config.RunContext)
	k := &Keeper{config: config, ctx: ctx, cancel: cancel, changed: make(chan struct{}, 1),
		held: map[string]*heldLease{}, recorded: map[string]BackgroundRecord{}, waiting: map[string]bool{}}
	records, err := config.Store.Load()
	if err != nil {
		slog.Warn("background temporary tunnels could not be read", "error", err)
	}
	for _, record := range records {
		if record.OSBootID != config.OSBootID {
			k.forget(record.TunnelID, true)
			continue
		}
		k.recorded[record.TunnelID] = record
	}
	config.Owners.onRegister(k.signal)
	return k, nil
}

// Changed is signaled when Sync would answer differently for the same list.
func (k *Keeper) Changed() <-chan struct{} { return k.changed }

func (k *Keeper) signal() {
	select {
	case k.changed <- struct{}{}:
	default:
	}
}

// Sync takes the machine's current list of tunnels, nil for one that has no lease, and returns the temporary ones to
// serve now, an on-demand one with its lifecycle. A held tunnel that is no longer in the list as a temporary one ended on
// the server or was made lasting, so its lease is let go.
func (k *Keeper) Sync(tunnels map[string]*LeasedTunnel) map[string]*LazyLifecycle {
	k.mu.Lock()
	defer k.mu.Unlock()
	serving := map[string]*LazyLifecycle{}
	if k.closed {
		return serving
	}
	for id, held := range k.held {
		if tunnel, listed := tunnels[id]; tunnel == nil {
			held.release()
			delete(k.held, id)
			k.forget(id, !listed)
		}
	}
	for id := range k.recorded {
		if tunnel, listed := tunnels[id]; tunnel == nil {
			delete(k.recorded, id)
			k.forget(id, !listed)
		}
	}
	for id := range k.waiting {
		if tunnels[id] == nil {
			delete(k.waiting, id)
		}
	}
	for id, tunnel := range tunnels {
		if tunnel == nil {
			continue
		}
		held := k.held[id]
		if held == nil {
			var err error
			if held, err = k.hold(id, *tunnel); err != nil {
				if !k.waiting[id] {
					slog.Info("temporary tunnel waits for its owner", "tunnel", id, "reason", err)
					k.waiting[id] = true
				}
				continue
			}
			delete(k.waiting, id)
			k.held[id] = held
		}
		if held.follow(tunnel.Lease) {
			serving[id] = held.lazy
		}
	}
	return serving
}

// hold takes a tunnel whose owner runs here. Callers hold k.mu.
func (k *Keeper) hold(id string, tunnel LeasedTunnel) (*heldLease, error) {
	lease := tunnel.Lease
	ctx, release := context.WithCancel(k.ctx)
	held := &heldLease{tunnelID: id, ownerSessionID: lease.OwnerSessionID, ownerSessionKind: lease.OwnerSessionKind, target: tunnel.Target,
		release: release, renewNow: make(chan struct{}, 1), term: LeaseTerm{Generation: lease.Generation, LeaseDeadline: lease.LeaseDeadline, UserDeadline: lease.UserDeadline}}
	var ownerDone <-chan struct{}
	releaseOwner := func() {}
	if lease.OwnerSessionKind == OwnerSessionLazyRuntime {
		if lease.Lazy == nil || lease.Lazy.InstallationGeneration != k.config.InstallationGeneration || lease.Lazy.BootID != k.config.BootID {
			release()
			return nil, fmt.Errorf("%w: it was opened for another start of this computer's service", ErrOwnerSessionBinding)
		}
		deadline := k.config.Now().Add(LazyAbsoluteLifetime)
		if lease.UserDeadline != nil && lease.UserDeadline.Before(deadline) {
			deadline = *lease.UserDeadline
		}
		held.lazy = newLazyLifecycle(ctx, k.config.Now, LazyIdleTimeout, LazyMaxStreamLifetime, deadline)
		ownerDone = held.lazy.Done()
	} else {
		var err error
		if ownerDone, err = k.owner(id, tunnel); err != nil {
			release()
			return nil, err
		}
		releaseOwner = func() {
			_ = k.config.Owners.ReleaseOwnerSession(lease.AccountID, k.config.MachineID, lease.OwnerSessionID)
		}
	}
	held.record = k.recorded[id]
	delete(k.recorded, id)
	k.remember(held)
	k.running.Add(1)
	go func() {
		defer safego.Report()
		defer k.running.Done()
		defer releaseOwner()
		defer release()
		k.keep(ctx, held, ownerDone)
	}()
	return held, nil
}

// owner is closed when the tunnel's owner session ends. After a restart the daemon registers the owner session of a
// recorded background tunnel again.
func (k *Keeper) owner(id string, tunnel LeasedTunnel) (<-chan struct{}, error) {
	lease := tunnel.Lease
	done := func() (<-chan struct{}, error) {
		return k.config.Owners.OwnerSessionDoneForTarget(lease.AccountID, k.config.MachineID, lease.OwnerSessionID, lease.OwnerSessionKind, tunnel.Target)
	}
	record, recorded := k.recorded[id]
	if !recorded || record.Foreground || record.OwnerSessionID != lease.OwnerSessionID {
		return done()
	}
	if _, _, err := k.config.Owners.RegisterMachineOwnerSession(k.config.MachineID, lease.OwnerSessionID, tunnel.Target); err != nil {
		return nil, err
	}
	// The held tunnel takes its own reference; this one only bridges the registration.
	defer k.config.Owners.ReleaseMachineOwnerSession(k.config.MachineID, lease.OwnerSessionID)
	return done()
}

// keep renews the lease until its owner or the lease ends, and ends the tunnel with its owner.
func (k *Keeper) keep(ctx context.Context, held *heldLease, ownerDone <-chan struct{}) {
	renewCtx, stopRenewing := context.WithCancel(ctx)
	defer stopRenewing()
	renewing := make(chan error, 1)
	go func() {
		defer safego.Report()
		renewing <- k.renewLoop(renewCtx, held)
	}()
	var lost error
	select {
	case <-ownerDone:
	case <-ctx.Done():
	case lost = <-renewing:
	}
	if ctx.Err() != nil && (k.ctx.Err() == nil || held.lazy == nil) {
		return // it left the list, or this start of the daemon ends and the next one resumes it
	}
	if errors.Is(lost, ErrLeasePermanent) {
		k.forget(held.tunnelID, false)
		return // served on: the next list has it without a lease
	}
	held.mu.Lock()
	held.ended = true
	generation := held.term.Generation
	held.mu.Unlock()
	k.signal()
	k.forget(held.tunnelID, true)
	if lost != nil {
		k.reportLost(ctx, held.tunnelID, lost)
	}
	// The server owns expiration. A host clock ahead of the server would turn natural expiry into an explicit stop.
	if errors.Is(lost, ErrLeaseExpired) {
		return
	}
	key, err := newSessionIdempotencyKey(nil)
	if err == nil {
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), TunnelLeaseDefaultShutdown)
		defer cancel()
		err = k.config.Leases.EndLease(endCtx, held.tunnelID, generation, key)
	}
	if err != nil {
		// Nobody renews it any more, so the server ends it after the owner's grace.
		slog.Warn("temporary tunnel was not ended on the server", "tunnel", held.tunnelID, "error", err)
	}
}

func (k *Keeper) reportLost(ctx context.Context, tunnelID string, lost error) {
	reason := "lease_lost"
	if errors.Is(lost, ErrLeaseExpired) {
		reason = "lease_expired"
	}
	slog.Warn("temporary tunnel ended", "tunnel", tunnelID, "reason", reason, "error", lost)
	if recorder := diagnostics.FromContext(ctx); recorder != nil {
		_ = recorder.RecordWithSupportReference("tunnel", "tunnel_lease_ended", "warning", supportref.FromContext(ctx), map[string]string{"reason": reason})
	}
}

// follow takes what the list says about the lease; a renewal that finished after the list was read stays. It reports
// whether the tunnel is served.
func (h *heldLease) follow(lease runtimewire.TunnelLease) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if lease.Generation >= h.term.Generation {
		moved := !equalOptionalTime(h.term.UserDeadline, lease.UserDeadline)
		h.term.Generation, h.term.UserDeadline = lease.Generation, lease.UserDeadline
		if moved {
			select {
			case h.renewNow <- struct{}{}:
			default:
			}
		}
	}
	return !h.ended
}

func (h *heldLease) current() LeaseTerm {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.term
}

func (h *heldLease) renewed(term LeaseTerm) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if term.Generation >= h.term.Generation {
		h.term = term
	}
}

// remember records a command's tunnel for the next start of the daemon, as a background one once the command handed it over.
func (k *Keeper) remember(held *heldLease) {
	if held.ownerSessionKind != OwnerSessionLocalLease {
		return
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	background := held.term.UserDeadline != nil && k.config.IsBackground != nil && k.config.IsBackground(held.ownerSessionID)
	if held.ended || held.record.TunnelID != "" && (held.record.Foreground != background || !held.record.Foreground) {
		return
	}
	held.record = BackgroundRecord{OSBootID: k.config.OSBootID, TunnelID: held.tunnelID, OwnerSessionID: held.ownerSessionID, Foreground: !background}
	if err := k.config.Store.Save(held.record); err != nil {
		slog.Warn("temporary tunnel will not survive a restart of this computer's service", "tunnel", held.tunnelID, "error", err)
	}
}

// forget drops the tunnel's record, and with ended what was captured for it.
func (k *Keeper) forget(tunnelID string, ended bool) {
	if err := k.config.Store.Remove(tunnelID); err != nil {
		slog.Warn("background tunnel record could not be removed", "tunnel", tunnelID, "error", err)
	}
	if ended && k.config.Dropped != nil {
		k.config.Dropped(tunnelID)
	}
}

// Shutdown stops renewing. A command's tunnel stays on the server for the next start; an on-demand one ends here.
func (k *Keeper) Shutdown(ctx context.Context) error {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
	k.cancel()
	done := make(chan struct{})
	go func() { k.running.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
