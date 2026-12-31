package tunnellease

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

var keeperTarget = LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}

// keeperLeases is the server a keeper asks. renew, when set, answers the n-th renewal; otherwise another minute.
type keeperLeases struct {
	mu     sync.Mutex
	renews int
	ends   []int64
	renew  func(n int) (LeaseTerm, error)
}

func (l *keeperLeases) RenewLease(context.Context, string, string) (LeaseTerm, error) {
	l.mu.Lock()
	l.renews++
	n, renew := l.renews, l.renew
	l.mu.Unlock()
	if renew != nil {
		return renew(n)
	}
	return LeaseTerm{Generation: 1, LeaseDeadline: time.Now().Add(time.Minute)}, nil
}

func (l *keeperLeases) EndLease(_ context.Context, _ string, generation int64, key string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ends = append(l.ends, generation)
	return nil
}

func (l *keeperLeases) counts() (renews, ends int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.renews, len(l.ends)
}

type keeperHarness struct {
	keeper  *Keeper
	owners  *RuntimeOwnerSessionRegistry
	dropped chan string
}

func newKeeperHarness(t *testing.T, leases LeaseKeeping, change func(*KeeperConfig)) *keeperHarness {
	t.Helper()
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	owners, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{MachineID: "machine_1", RuntimeDone: done})
	if err != nil {
		t.Fatal(err)
	}
	h := &keeperHarness{owners: owners, dropped: make(chan string, 8)}
	config := KeeperConfig{MachineID: "machine_1", InstallationGeneration: 1, BootID: "boot_1", OSBootID: "os_1", Leases: leases, Owners: owners,
		RunContext: ctx, Store: NewBackgroundStore(filepath.Join(t.TempDir(), "background.json")), Dropped: func(id string) { h.dropped <- id }}
	if change != nil {
		change(&config)
	}
	if h.keeper, err = NewKeeper(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = h.keeper.Shutdown(context.Background())
		cancel()
		close(done)
	})
	return h
}

func (h *keeperHarness) register(t *testing.T) {
	t.Helper()
	if _, _, err := h.owners.RegisterMachineOwnerSession("machine_1", "owner_1", keeperTarget); err != nil {
		t.Fatal(err)
	}
}

func (h *keeperHarness) serves(tunnel *LeasedTunnel) bool {
	_, ok := h.keeper.Sync(map[string]*LeasedTunnel{"tunnel_1": tunnel})["tunnel_1"]
	return ok
}

func keeperTunnel(left time.Duration, userDeadline *time.Time) *LeasedTunnel {
	return &LeasedTunnel{Target: keeperTarget, Lease: runtimewire.TunnelLease{AccountID: "account_1", Generation: 1, OwnerSessionID: "owner_1",
		OwnerSessionKind: OwnerSessionLocalLease, LeaseDeadline: time.Now().Add(left), UserDeadline: userDeadline}}
}

func keeperEventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for wait := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(wait) {
			t.Fatal(what)
		}
	}
}

// short makes every renewal answer a short foreground lease, so the next one follows at once.
func short(int) (LeaseTerm, error) {
	return LeaseTerm{Generation: 1, LeaseDeadline: time.Now().Add(20 * time.Millisecond)}, nil
}

func TestKeeperRenewsWhileTheOwnerRunsAndEndsTheTunnelWhenItsOwnerIsGone(t *testing.T) {
	leases := &keeperLeases{renew: short}
	h := newKeeperHarness(t, leases, nil)
	tunnel := keeperTunnel(20*time.Millisecond, nil)
	if h.serves(tunnel) {
		t.Fatal("held before its owner is here")
	}
	h.register(t)
	select {
	case <-h.keeper.Changed():
	case <-time.After(time.Second):
		t.Fatal("a new owner session did not wake the list")
	}
	if !h.serves(tunnel) {
		t.Fatal("not served with its owner here")
	}
	keeperEventually(t, "not renewed", func() bool { n, _ := leases.counts(); return n >= 3 })
	if err := h.owners.CloseMachineOwnerSession("machine_1", "owner_1"); err != nil {
		t.Fatal(err)
	}
	keeperEventually(t, "the tunnel was not ended with its owner", func() bool { _, ends := leases.counts(); return ends == 1 })
	if h.serves(tunnel) {
		t.Fatal("served after its owner is gone")
	}
	if got := <-h.dropped; got != "tunnel_1" {
		t.Fatalf("dropped %q", got)
	}
}

// An owner lease that is not renewed past its time to live ends the tunnel.
func TestKeeperEndsTheTunnelWhenItsOwnerLeaseExpires(t *testing.T) {
	leases := &keeperLeases{}
	h := newKeeperHarness(t, leases, nil)
	owners, err := NewOwnerSessionLeaseManager(OwnerSessionLeaseManagerConfig{MachineID: "machine_1", ControlToken: "control_secret", Registry: h.owners})
	if err != nil {
		t.Fatal(err)
	}
	defer owners.Close()
	owner, err := owners.Acquire(OwnerSessionLeaseRequest{Target: keeperTarget}, "foreground_1")
	if err != nil {
		t.Fatal(err)
	}
	tunnel := keeperTunnel(time.Minute, nil)
	tunnel.Lease.OwnerSessionID = owner.OwnerSessionID
	if !h.serves(tunnel) {
		t.Fatal("not served with its owner here")
	}
	owners.Sweep(time.Now().Add(maxOwnerSessionLeaseTTL + time.Second))
	keeperEventually(t, "the tunnel outlived its owner lease", func() bool { _, ends := leases.counts(); return ends == 1 })
}

// restart holds a command's tunnel in one start of the daemon and stops it, returning what the next start is given.
func restart(t *testing.T, leases *keeperLeases, background, limited bool) (func(*KeeperConfig), *LeasedTunnel) {
	t.Helper()
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "background.json"))
	change := func(config *KeeperConfig) {
		config.Store = store
		config.IsBackground = func(string) bool { return background }
	}
	first := newKeeperHarness(t, leases, change)
	first.register(t)
	var deadline *time.Time
	if limited {
		at := time.Now().Add(time.Hour)
		deadline = &at
	}
	tunnel := keeperTunnel(time.Minute, deadline)
	if !first.serves(tunnel) {
		t.Fatal("not served")
	}
	if err := first.keeper.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ends := leases.counts(); ends != 0 {
		t.Fatal("a restart of the daemon ended the tunnel")
	}
	return change, tunnel
}

func TestKeeperResumesABackgroundTunnelAfterARestart(t *testing.T) {
	leases := &keeperLeases{}
	change, tunnel := restart(t, leases, true, true)
	if !newKeeperHarness(t, leases, change).serves(tunnel) {
		t.Fatal("a background tunnel was not resumed")
	}
}

// A command handed to the background without a time limit is a background one too.
func TestKeeperResumesABackgroundTunnelWithoutATimeLimit(t *testing.T) {
	leases := &keeperLeases{}
	change, tunnel := restart(t, leases, true, false)
	if !newKeeperHarness(t, leases, change).serves(tunnel) {
		t.Fatal("a background tunnel without a time limit was not resumed")
	}
}

func TestKeeperHoldsAForegroundTunnelAgainWhenItsCommandReattaches(t *testing.T) {
	leases := &keeperLeases{}
	change, tunnel := restart(t, leases, false, true)
	next := newKeeperHarness(t, leases, change)
	if next.serves(tunnel) {
		t.Fatal("served before its command reattached")
	}
	next.register(t)
	if !next.serves(tunnel) {
		t.Fatal("not served after its command reattached")
	}
}

func TestKeeperDoesNotResumeAfterAReboot(t *testing.T) {
	leases := &keeperLeases{}
	change, tunnel := restart(t, leases, true, true)
	next := newKeeperHarness(t, leases, func(config *KeeperConfig) {
		change(config)
		config.OSBootID = "os_2"
	})
	if next.serves(tunnel) {
		t.Fatal("resumed after a reboot")
	}
	if len(next.dropped) != 1 {
		t.Fatal("what was kept for it was not dropped")
	}
}

func TestKeeperForgetsARecordedTunnelThatLeftTheList(t *testing.T) {
	leases := &keeperLeases{}
	change, _ := restart(t, leases, true, true)
	next := newKeeperHarness(t, leases, change)
	next.keeper.Sync(map[string]*LeasedTunnel{})
	if len(next.dropped) != 1 {
		t.Fatal("what was kept for it was not dropped")
	}
}

func TestKeeperLetsAPermanentTunnelGoWithoutEndingIt(t *testing.T) {
	leases := &keeperLeases{renew: func(int) (LeaseTerm, error) { return LeaseTerm{}, ErrLeasePermanent }}
	h := newKeeperHarness(t, leases, nil)
	h.register(t)
	if !h.serves(keeperTunnel(20*time.Millisecond, nil)) {
		t.Fatal("not served")
	}
	keeperEventually(t, "not renewed", func() bool { n, _ := leases.counts(); return n >= 1 })
	// The next list has it without a lease.
	if serving := h.keeper.Sync(map[string]*LeasedTunnel{"tunnel_1": nil}); len(serving) != 0 {
		t.Fatalf("a tunnel without a lease is held: %v", serving)
	}
	if _, ends := leases.counts(); ends != 0 || len(h.dropped) != 0 {
		t.Fatalf("a permanent tunnel was ended (%d) or what it captured dropped (%d)", ends, len(h.dropped))
	}
}

// A tunnel may have been made permanent since the last renewal, so the keeper asks once more at the time limit; one
// that was not ends, and the server owns that expiry.
func TestKeeperAsksAtTheLimitWhetherTheTunnelWasMadePermanent(t *testing.T) {
	for name, permanent := range map[string]bool{"permanent": true, "not": false} {
		t.Run(name, func(t *testing.T) {
			// Round(0): the wall clock, as the keeper compares. By the monotonic clock the limit can be some microseconds
			// later, and the keeper's one question would seem to come before it.
			limit := time.Now().Add(200 * time.Millisecond).Round(0)
			var asked atomic.Bool
			leases := &keeperLeases{renew: func(int) (LeaseTerm, error) {
				if !time.Now().Before(limit) {
					asked.Store(true)
					if permanent {
						return LeaseTerm{}, ErrLeasePermanent
					}
				}
				return LeaseTerm{Generation: 1, LeaseDeadline: limit, UserDeadline: &limit}, nil
			}}
			h := newKeeperHarness(t, leases, nil)
			h.register(t)
			tunnel := keeperTunnel(200*time.Millisecond, &limit)
			tunnel.Lease.LeaseDeadline = limit
			if !h.serves(tunnel) {
				t.Fatal("not served")
			}
			keeperEventually(t, "not asked at the limit", asked.Load)
			time.Sleep(100 * time.Millisecond)
			if _, ends := leases.counts(); ends != 0 {
				t.Fatal("the keeper ended a tunnel the server ends or keeps")
			}
			if permanent != (len(h.dropped) == 0) {
				t.Fatalf("permanent %v, dropped %d", permanent, len(h.dropped))
			}
		})
	}
}

func TestKeeperEndsATunnelWhoseRenewalIsRefused(t *testing.T) {
	old := ownerRefusalWindow
	ownerRefusalWindow = 100 * time.Millisecond
	defer func() { ownerRefusalWindow = old }()
	for name, refusal := range map[string]error{"lost": errors.New("lease is terminal"), "refused for good": &api.APIError{Status: http.StatusForbidden}} {
		t.Run(name, func(t *testing.T) {
			leases := &keeperLeases{renew: func(int) (LeaseTerm, error) { return LeaseTerm{}, refusal }}
			h := newKeeperHarness(t, leases, nil)
			h.register(t)
			h.serves(keeperTunnel(20*time.Millisecond, nil))
			keeperEventually(t, "the tunnel was not ended", func() bool { _, ends := leases.counts(); return ends == 1 })
		})
	}
}

// A machine removed from Paperboat gets a final answer: it asks once and lets the tunnel go.
func TestKeeperOfARemovedMachineAsksOnce(t *testing.T) {
	leases := &keeperLeases{renew: func(int) (LeaseTerm, error) {
		return LeaseTerm{}, &api.APIError{Status: http.StatusUnauthorized, Code: "machine_not_active"}
	}}
	h := newKeeperHarness(t, leases, nil)
	h.register(t)
	h.serves(keeperTunnel(20*time.Millisecond, nil))
	keeperEventually(t, "the tunnel was not ended", func() bool { _, ends := leases.counts(); return ends == 1 })
	if asked, _ := leases.counts(); asked != 1 {
		t.Fatalf("asked %d times", asked)
	}
}

// X-26: a host just back from sleep is refused (401 expired credential, 403 presence, 412 generation) for a few
// seconds; the lease survives it.
func TestKeeperRenewalSurvivesRefusalsUntilThePresenceReturns(t *testing.T) {
	refusals := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusPreconditionFailed}
	leases := &keeperLeases{renew: func(n int) (LeaseTerm, error) {
		if n <= len(refusals) {
			return LeaseTerm{}, &api.APIError{Status: refusals[n-1]}
		}
		return LeaseTerm{Generation: 1, LeaseDeadline: time.Now().Add(time.Minute)}, nil
	}}
	h := newKeeperHarness(t, leases, nil)
	h.register(t)
	tunnel := keeperTunnel(20*time.Millisecond, nil)
	h.serves(tunnel)
	keeperEventually(t, "no renewal succeeded", func() bool { n, _ := leases.counts(); return n > len(refusals) })
	if _, ends := leases.counts(); ends != 0 || !h.serves(tunnel) {
		t.Fatal("lease lost on a refusal that clears")
	}
}

// A foreground lease (no user deadline) outlives a sleep: the clock is past its deadline until a renewal gets through.
func TestKeeperForegroundLeaseSurvivesAClockJump(t *testing.T) {
	leases := &keeperLeases{renew: func(n int) (LeaseTerm, error) {
		if n <= 2 {
			return LeaseTerm{}, sessionTemporaryError{}
		}
		return LeaseTerm{Generation: 1, LeaseDeadline: time.Now().Add(3 * time.Hour)}, nil
	}}
	h := newKeeperHarness(t, leases, func(config *KeeperConfig) {
		config.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	})
	h.register(t)
	tunnel := keeperTunnel(time.Hour, nil)
	h.serves(tunnel)
	keeperEventually(t, "not renewed after the clock jump", func() bool { n, _ := leases.counts(); return n >= 3 })
	if _, ends := leases.counts(); ends != 0 || !h.serves(tunnel) {
		t.Fatal("the foreground tunnel ended on a clock jump")
	}
}

func TestKeeperLeaseWithAUserDeadlineExpiresOnAClockJump(t *testing.T) {
	leases := &keeperLeases{renew: func(int) (LeaseTerm, error) { return LeaseTerm{}, sessionTemporaryError{} }}
	h := newKeeperHarness(t, leases, func(config *KeeperConfig) {
		config.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	})
	h.register(t)
	deadline := time.Now().Add(time.Hour)
	tunnel := keeperTunnel(time.Hour, &deadline)
	h.serves(tunnel)
	keeperEventually(t, "served past its limit", func() bool { return !h.serves(tunnel) })
	if _, ends := leases.counts(); ends != 0 {
		t.Fatal("the server owns expiry")
	}
}

// An answer that arrives after the user deadline is an expiry: no end is sent.
func TestKeeperLateRenewalAnswerIsAnExpiry(t *testing.T) {
	var jump atomic.Int64
	deadline := time.Now().Add(100 * time.Millisecond)
	leases := &keeperLeases{renew: func(int) (LeaseTerm, error) {
		jump.Store(int64(time.Hour))
		return LeaseTerm{Generation: 1, LeaseDeadline: deadline, UserDeadline: &deadline}, nil
	}}
	h := newKeeperHarness(t, leases, func(config *KeeperConfig) {
		config.Now = func() time.Time { return time.Now().Add(time.Duration(jump.Load())) }
	})
	h.register(t)
	tunnel := keeperTunnel(100*time.Millisecond, &deadline)
	h.serves(tunnel)
	keeperEventually(t, "served past its limit", func() bool { return !h.serves(tunnel) })
	if _, ends := leases.counts(); ends != 0 {
		t.Fatal("an expired lease was ended by the machine")
	}
}

func TestKeeperLeavesAnExpiredLeaseToTheServer(t *testing.T) {
	leases := &keeperLeases{renew: func(int) (LeaseTerm, error) { return LeaseTerm{}, sessionTemporaryError{} }}
	h := newKeeperHarness(t, leases, nil)
	h.register(t)
	deadline := time.Now().Add(900 * time.Millisecond)
	tunnel := keeperTunnel(900*time.Millisecond, &deadline)
	h.serves(tunnel)
	keeperEventually(t, "served past its limit", func() bool { return !h.serves(tunnel) })
	if renews, ends := leases.counts(); renews < 2 || ends != 0 {
		t.Fatalf("renewals %d (want retries), ends %d (want none)", renews, ends)
	}
}

// An on-demand tunnel is held for one start of the daemon, and ends when that start does.
func TestKeeperHoldsAnOnDemandTunnelForThisStartOnly(t *testing.T) {
	leases := &keeperLeases{}
	h := newKeeperHarness(t, leases, nil)
	tunnel := keeperTunnel(time.Minute, nil)
	tunnel.Lease.OwnerSessionKind = OwnerSessionLazyRuntime
	tunnel.Lease.Lazy = &runtimewire.LazyBinding{PolicyID: "policy_1", PolicyGeneration: 1, InstallationGeneration: 1, BootID: "boot_0"}
	if h.serves(tunnel) {
		t.Fatal("held a tunnel opened for another start")
	}
	tunnel.Lease.Lazy.BootID = "boot_1"
	serving := h.keeper.Sync(map[string]*LeasedTunnel{"tunnel_1": tunnel})
	if serving["tunnel_1"] == nil {
		t.Fatal("no on-demand lifecycle")
	}
	if err := h.keeper.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ends := leases.counts(); ends != 1 {
		t.Fatalf("ends = %d, want the on-demand tunnel ended", ends)
	}
}

// A served background owner lease stays past its limit by the grace, in which the keeper asks the server.
func TestBackgroundOwnerLeaseOutlivesItsLimitByTheGrace(t *testing.T) {
	h := newKeeperHarness(t, &keeperLeases{}, nil)
	now := time.Now()
	owners, err := NewOwnerSessionLeaseManager(OwnerSessionLeaseManagerConfig{MachineID: "machine_1", ControlToken: "control_secret", Registry: h.owners, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer owners.Close()
	limit := now.Add(time.Hour)
	owner, err := owners.Acquire(OwnerSessionLeaseRequest{Target: keeperTarget, Background: true, ExpiresAt: &limit}, "background_1")
	if err != nil {
		t.Fatal(err)
	}
	done, err := h.owners.OwnerSessionDoneForTarget("account_1", "machine_1", owner.OwnerSessionID, OwnerSessionLocalLease, keeperTarget)
	if err != nil {
		t.Fatal(err)
	}
	owners.Sweep(now)
	owners.Sweep(limit.Add(time.Second))
	select {
	case <-done:
		t.Fatal("ended at its limit, before the keeper could ask")
	default:
	}
	owners.Sweep(limit.Add(backgroundOwnerGrace))
	select {
	case <-done:
	default:
		t.Fatal("the owner lease outlived its grace")
	}
}

func TestBackgroundStoreRoundTripsAndIgnoresAnUnreadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.json")
	store := NewBackgroundStore(path)
	want := BackgroundRecord{OSBootID: "os_1", TunnelID: "tunnel_1", OwnerSessionID: "owner_1", Foreground: true}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}
	if got, err := NewBackgroundStore(path).Load(); err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("loaded %+v, %v", got, err)
	}
	if err := store.Remove("tunnel_1"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(); err != nil || len(got) != 0 {
		t.Fatalf("after remove %+v, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	newKeeperHarness(t, &keeperLeases{}, func(config *KeeperConfig) { config.Store = NewBackgroundStore(path) })
}
