package rootupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// P7 review (Windows swap): when both moves fail and the installed path is left empty, the kept previous version
// is put back; before, pending.json was cleared and the machine had no pb at all.
func TestSwapThatLeavesNoBinaryRestoresThePreviousVersion(t *testing.T) {
	h := setup(t, oldVersion)
	original := swapStaged
	t.Cleanup(func() { swapStaged = original })
	swapStaged = func(_ context.Context, _, binary, _ string) error {
		_ = os.Remove(binary) // moved aside, then neither the new one nor the old one could be moved in
		return errors.New("the file is locked")
	}
	if _, err := New(h.deps).Now(context.Background()); err == nil {
		t.Fatal("a failed swap reported success")
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("installed binary after a failed swap = %q", got)
	}
	if exists(updatePath(pendingName)) {
		t.Fatal("pending left after the previous version was put back")
	}
}

// If even the previous version cannot be put back, pending.json stays so the next start sees what happened.
func TestSwapThatLeavesNoBinaryKeepsPendingWhenRestoreFails(t *testing.T) {
	h := setup(t, oldVersion)
	original := swapStaged
	t.Cleanup(func() { swapStaged = original })
	swapStaged = func(_ context.Context, _, binary, _ string) error {
		_ = os.Remove(binary)
		_ = os.Remove(PreviousBinary())
		return errors.New("the file is locked")
	}
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrRestoreFailed) {
		t.Fatalf("err = %v", err)
	}
	if !exists(updatePath(pendingName)) {
		t.Fatal("pending cleared although the machine has no binary")
	}
}

// P7 review: user mode (or a build with no release source) never acts on update state at start.
func TestEarlyStartAndConfirmDoNothingWhenUnsupported(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.Supported = func() error { return ErrUnsupported }
	for range 3 {
		if err := New(next).EarlyStart(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if got := h.read(h.binary); got != "new binary bytes" || !exists(updatePath(pendingName)) {
		t.Fatalf("unsupported updater acted: binary %q, pending %v", got, exists(updatePath(pendingName)))
	}
}

// Fable D1: BeforeRestart (the machine guard's fail-closed) runs before every restart, update and rollback.
func TestBeforeRestartRunsBeforeEveryRestart(t *testing.T) {
	h := setup(t, oldVersion)
	var mu sync.Mutex
	var calls []string
	h.deps.BeforeRestart = func() { mu.Lock(); calls = append(calls, "guard"); mu.Unlock() }
	restart := h.deps.Restart
	h.deps.Restart = func(ctx context.Context) error {
		mu.Lock()
		calls = append(calls, "restart")
		mu.Unlock()
		return restart(ctx)
	}
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 4 || calls[0] != "guard" || calls[1] != "restart" || calls[2] != "guard" || calls[3] != "restart" {
		t.Fatalf("calls = %v", calls)
	}
}

// The state chain check refuses a directory outside root/.
func TestStateChainRefusesAPathOutsideRoot(t *testing.T) {
	_ = setup(t, oldVersion)
	if err := checkStateChain(t.TempDir()); !errors.Is(err, errForeignStateDir) {
		t.Fatalf("err = %v", err)
	}
	if err := checkStateChain(statedir.UpdateDir()); err != nil {
		t.Fatal(err)
	}
}

func validPending(from, to string) Pending {
	sum := sha256.Sum256([]byte("old binary"))
	return Pending{From: from, To: to, At: time.Now(), PreviousSHA256: hex.EncodeToString(sum[:]), PreviousLength: int64(len("old binary"))}
}

// P7 DeepSeek review: a reboot or service stop while the new version waits for its host child is not an early
// death. Before, the next start counted 2, rolled back the healthy version and marked it bad.
func TestOrderlyStopDuringConfirmDoesNotRollBack(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.ReadyLimit = time.Minute
	for start := 0; start < 3; start++ {
		if err := New(next).EarlyStart(context.Background()); err != nil {
			t.Fatalf("start %d: EarlyStart = %v", start, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		err := New(next).ConfirmOrRollback(ctx, func(context.Context) bool { cancel(); return false })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("start %d: ConfirmOrRollback = %v", start, err)
		}
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("healthy version rolled back: %q", got)
	}
	if bad, _ := isBad(newVersion); bad {
		t.Fatal("healthy version marked bad")
	}
}

// P7 DeepSeek review: `pb update` while this start confirms the previous update must not replace pending.json or
// pb.previous under it.
func TestApplyRefusedWhileConfirmRuns(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	updater := New(next)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	done := make(chan error, 1)
	go func() {
		done <- updater.ConfirmOrRollback(context.Background(), func(context.Context) bool { once.Do(func() { close(entered); <-release }); return true })
	}()
	<-entered
	h.source.release.Version = "2026.12.11.1" // newer than the running version, so Now reaches apply
	_, err := updater.Now(context.Background())
	close(release)
	confirmErr := <-done
	if !errors.Is(err, ErrInProgress) {
		t.Fatalf("apply during confirm: err = %v", err)
	}
	if confirmErr != nil {
		t.Fatal(confirmErr)
	}
}

// P7 DeepSeek review: a pending record without the previous version's digest is never acted on; before, the
// rollback copied whatever pb.previous held over the installed binary unverified.
func TestPendingWithoutPreviousDigestIsNeverRestored(t *testing.T) {
	h := setup(t, newVersion)
	if err := os.WriteFile(PreviousBinary(), []byte("unverified"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(pendingName, Pending{From: oldVersion, To: newVersion, Starts: rollbackStarts}); err != nil {
		t.Fatal(err)
	}
	if err := New(h.deps).EarlyStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := New(h.deps).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); err == nil {
		t.Fatal("an incomplete pending record was accepted")
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("unverified previous installed: %q", got)
	}
	if err := installBinary(context.Background(), PreviousBinary(), h.binary, 0, "", oldVersion); err == nil {
		t.Fatal("installBinary accepted no length and digest")
	}
}

// A candidate whose host child says ready and fails a moment later must roll back like one that never got ready.
// Before the stability window it was confirmed at its ready line and pending.json cleared.
func TestHostThatFailsAfterReadyRollsBack(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.StabilityWindow = time.Minute // never elapses: only the failing poll ends the window
	calls := 0
	ready := func(context.Context) bool { calls++; return calls <= 3 } // ready, then gone inside the window
	err := New(next).ConfirmOrRollback(context.Background(), ready)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	if last, _ := readLast(); last == nil || !strings.Contains(last.Error, "stopped within") {
		t.Fatalf("rolled back for another reason than the stability window: %+v", last)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if bad, _ := isBad(newVersion); !bad || exists(updatePath(pendingName)) {
		t.Fatalf("bad %v, pending left %v", bad, exists(updatePath(pendingName)))
	}
	if last, _ := readLast(); last == nil || last.Result != "rolled_back" {
		t.Fatalf("last = %+v", last)
	}
}

// An admin stop or hold inside the stability window is not a failure: the window stands still until the host child is
// ready again. A not-ready host child with no pause is (TestHostThatFailsAfterReadyRollsBack).
func TestPausedHostDoesNotFailTheStabilityWindow(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.Paused = func() bool { return true }
	calls := 0
	// Ready, then down on purpose for several polls (longer than the whole window), then ready again.
	ready := func(context.Context) bool { calls++; return calls == 1 || calls > 8 }
	if err := New(next).ConfirmOrRollback(context.Background(), ready); err != nil {
		t.Fatalf("a paused host child rolled the update back: %v", err)
	}
	if calls <= 8 {
		t.Fatalf("the stability window ended while the host child was paused (%d polls)", calls)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("binary = %q", got)
	}
	if bad, _ := isBad(newVersion); bad {
		t.Fatal("version marked bad")
	}
}

// pb update status shows the automatic updater's last and next check; UpdateSettings wakes it.
func TestStateShowsTheSchedulersChecks(t *testing.T) {
	h := setup(t, oldVersion)
	updater := New(h.deps)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- updater.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := updater.State()
		if err != nil {
			t.Fatal(err)
		}
		var status Status
		if err := json.Unmarshal(raw, &status); err != nil {
			t.Fatal(err)
		}
		if !status.LastCheck.IsZero() && !status.NextCheck.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no check recorded in the status: %s", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

// An orderly stop inside the stability window (not only before ready) resets the start count and rolls nothing back.
func TestOrderlyStopInsideTheStabilityWindowKeepsTheUpdate(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	if err := New(next).EarlyStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	next.StabilityWindow = time.Minute // never elapses: the stop comes at the third poll
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := New(next).ConfirmOrRollback(ctx, func(context.Context) bool {
		if calls++; calls == 3 {
			cancel()
		}
		return true
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if pending, _ := readPending(); pending == nil || pending.Starts != 0 {
		t.Fatalf("pending after the stop = %+v", pending)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("binary = %q", got)
	}
}

// Confirmation started before Run installed the updater waits for it: a rollback needs Run's Restart.
func TestConfirmUsesTheUpdaterRunInstalls(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	t.Cleanup(func() { current.Store(nil) })
	current.Store(nil)
	go func() {
		time.Sleep(50 * time.Millisecond)
		current.Store(New(next))
	}()
	err := ConfirmOrRollback(context.Background(), func(context.Context) bool { return false })
	if !errors.Is(err, ErrRolledBack) || errors.Is(err, ErrNoRestart) {
		t.Fatalf("err = %v (a default updater has no Restart)", err)
	}
	h.waitExit()
}

// A pending record (an unconfirmed update) refuses a new apply: it would replace pending.json and pb.previous under the
// confirmation, which then deletes the new record and leaves the new version with no rollback. The scheduler defers.
func TestApplyRefusedWhilePendingAndAutomaticDefers(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	if err := writeJSON(pendingName, validPending(oldVersion, newVersion)); err != nil {
		t.Fatal(err)
	}
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrInProgress) {
		t.Fatalf("Now with a pending update: err = %v", err)
	}
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || !result.Deferred || h.source.fetches() != 0 {
		t.Fatalf("automatic check with a pending update: %+v, %v, fetches %d", result, err, h.source.fetches())
	}
}

// pb update settings prints the configured local time and the next maintenance window from the status.
func TestStateShowsMaintenanceTimeAndNextWindow(t *testing.T) {
	h := setup(t, oldVersion)
	settings := autoupdate.DefaultPreferences(true)
	settings.LocalTime = "03:30"
	if err := saveSettings(settings); err != nil {
		t.Fatal(err)
	}
	read := func() Status {
		raw, err := New(h.deps).State()
		if err != nil {
			t.Fatal(err)
		}
		var status Status
		if err := json.Unmarshal(raw, &status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	on := read()
	if on.LocalTime != "03:30" || !on.NextMaintenance.After(time.Now()) {
		t.Fatalf("automatic on: local_time %q, next %v", on.LocalTime, on.NextMaintenance)
	}
	settings.Enabled = false
	if err := saveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if off := read(); off.LocalTime != "03:30" || !off.NextMaintenance.IsZero() {
		t.Fatalf("automatic off: local_time %q, next %v", off.LocalTime, off.NextMaintenance)
	}
}
