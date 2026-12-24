package rootupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/clientupdate"
)

const (
	oldVersion = "2026.12.9.1"
	newVersion = "2026.12.10.1"
)

type fakeSource struct {
	release Release
	data    []byte
	found   bool
	err     error // Resolve's error (the release server unreachable)
	mu      sync.Mutex
	fetched int
}

func (s *fakeSource) Resolve(context.Context, string) (Release, bool, error) {
	return s.release, s.found, s.err
}
func (s *fakeSource) ResolveManual(context.Context, string) (Release, bool, error) {
	return s.release, s.found, nil
}
func (s *fakeSource) Fetch(context.Context, Release) (io.ReadCloser, error) {
	s.mu.Lock()
	s.fetched++
	s.mu.Unlock()
	return io.NopCloser(bytes.NewReader(s.data)), nil
}
func (s *fakeSource) fetches() int { s.mu.Lock(); defer s.mu.Unlock(); return s.fetched }

func newSource(data []byte) *fakeSource {
	sum := sha256.Sum256(data)
	return &fakeSource{found: true, data: data, release: Release{Version: newVersion, SHA256: hex.EncodeToString(sum[:]), Length: int64(len(data)), Platform: runtime.GOOS, Architecture: runtime.GOARCH, ManifestSHA256: hex.EncodeToString(sum[:])}}
}

type restarts struct {
	ch chan struct{}
}

func (r *restarts) restart(context.Context) error {
	select {
	case r.ch <- struct{}{}:
	default:
	}
	return nil
}

type harness struct {
	t      *testing.T
	binary string
	source *fakeSource
	exits  *restarts
	deps   Deps
}

func setup(t *testing.T, version string) *harness {
	t.Helper()
	testRoot(t)
	if err := os.MkdirAll(statedir.UpdateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	binary := filepath.Join(binDir, "pb")
	if err := os.WriteFile(binary, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, binary: binary, source: newSource([]byte("new binary bytes")), exits: &restarts{ch: make(chan struct{}, 4)}}
	h.deps = Deps{
		Version: version, Binary: binary, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MachineID: func(context.Context) (string, error) { return "machine-1", nil },
		Eligible:  func(context.Context) bool { return true },
		Busy:      func(context.Context) (bool, string, error) { return false, "", nil },
		NewSource: func(string) (Source, error) { return h.source, nil },
		Server:    func() string { return "https://server.example.test" },
		AskServer: func(context.Context, string) (clientupdate.Policy, error) {
			return clientupdate.Policy{ServerVersion: h.source.release.Version}, nil
		},
		Verify:  func(context.Context, string, Release) error { return nil },
		Restart: h.exits.restart, Supported: func() error { return nil },
		Validate:    func(string, string, string) error { return nil },
		VersionOf:   func(context.Context, string) (string, error) { return newVersion, nil },
		CheckBinary: func(string) error { return nil },
		BusyLimit:   50 * time.Millisecond, BusyPoll: 5 * time.Millisecond,
		ReadyLimit: 50 * time.Millisecond, ReadyPoll: 5 * time.Millisecond,
		StabilityWindow: 40 * time.Millisecond, StabilityPoll: 5 * time.Millisecond,
		AutomaticDefault: true,
	}
	return h
}

func (h *harness) read(path string) string {
	h.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func (h *harness) waitExit() {
	h.t.Helper()
	select {
	case <-h.exits.ch:
	case <-time.After(5 * time.Second):
		h.t.Fatal("no restart")
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestNowReplacesBinaryKeepsPreviousRecordsPendingAndRestarts(t *testing.T) {
	h := setup(t, oldVersion)
	raw, err := New(h.deps).Now(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var outcome Outcome
	if err := json.Unmarshal(raw, &outcome); err != nil || outcome.Result != "restarting" || outcome.To != newVersion {
		t.Fatalf("outcome %s, %v", raw, err)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("installed binary = %q", got)
	}
	if got := h.read(PreviousBinary()); got != "old binary" {
		t.Fatalf("pb.previous = %q", got)
	}
	pending, err := readPending()
	if err != nil || pending == nil || pending.From != oldVersion || pending.To != newVersion || pending.PreviousLength != int64(len("old binary")) {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	h.waitExit()
}

func TestVerifyFailureLeavesInstalledBinaryUntouched(t *testing.T) {
	h := setup(t, oldVersion)
	h.deps.Verify = func(context.Context, string, Release) error { return errors.New("bad signature") }
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("installed binary changed: %q", got)
	}
	if exists(PreviousBinary()) || exists(updatePath(pendingName)) {
		t.Fatal("previous copy or pending record written before verification passed")
	}
	if p, _ := readLast(); p == nil || p.Result != "failed" {
		t.Fatalf("last = %+v", p)
	}
}

func TestDigestMismatchLeavesInstalledBinaryUntouched(t *testing.T) {
	h := setup(t, oldVersion)
	h.source.data = []byte("tampered binary!") // same length, other bytes
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("installed binary changed: %q", got)
	}
	entries, _ := os.ReadDir(statedir.UpdateDir())
	for _, entry := range entries {
		if entry.Name() != "last.json" && entry.Name() != serverName {
			t.Fatalf("left %s in the update dir", entry.Name())
		}
	}
}

func TestOversizedDownloadRefused(t *testing.T) {
	h := setup(t, oldVersion)
	h.source.data = append([]byte("new binary bytes"), 'x')
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("installed binary changed: %q", got)
	}
}

func TestNowUpToDate(t *testing.T) {
	h := setup(t, newVersion)
	raw, err := New(h.deps).Now(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var outcome Outcome
	_ = json.Unmarshal(raw, &outcome)
	if outcome.Result != "up_to_date" || h.source.fetches() != 0 {
		t.Fatalf("outcome %s, fetches %d", raw, h.source.fetches())
	}
}

func TestConfirmClearsPendingWhenHostReady(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	// Next start: the new binary runs.
	next := h.deps
	next.Version = newVersion
	calls := 0
	var deadline time.Time
	err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool {
		if calls++; calls == 1 {
			// win-diff-3 F4: while confirming, pending.json names the latest rollback time for pb doctor.
			if pending, err := readPending(); err == nil && pending != nil {
				deadline = pending.Deadline
			}
		}
		return calls >= 2
	})
	if err != nil {
		t.Fatal(err)
	}
	if deadline.IsZero() {
		t.Fatal("the confirming start recorded no deadline")
	}
	if exists(updatePath(pendingName)) {
		t.Fatal("pending not cleared")
	}
	if last, _ := readLast(); last == nil || last.Result != "updated" || last.From != oldVersion || last.To != newVersion {
		t.Fatalf("last = %+v", last)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("binary = %q", got)
	}
}

func TestRollbackOnFailedHealthMarksBadAndRestarts(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false })
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary not restored: %q", got)
	}
	if bad, _ := isBad(newVersion); !bad {
		t.Fatal("version not marked bad")
	}
	if exists(updatePath(pendingName)) {
		t.Fatal("pending not cleared")
	}
	if last, _ := readLast(); last == nil || last.Result != "rolled_back" {
		t.Fatalf("last = %+v", last)
	}
	h.waitExit()
}

func TestRollbackRefusesAlteredPreviousBinary(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	if err := os.WriteFile(PreviousBinary(), []byte("evil binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	next := h.deps
	next.Version = newVersion
	err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false })
	if !errors.Is(err, ErrRestoreFailed) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("binary replaced by an unverified previous copy: %q", got)
	}
	if !exists(updatePath(pendingName)) {
		t.Fatal("pending dropped although the rollback did not happen")
	}
}

func TestPendingForOtherVersionIsCleared(t *testing.T) {
	h := setup(t, oldVersion)
	if err := writeJSON(pendingName, validPending(oldVersion, newVersion)); err != nil {
		t.Fatal(err)
	}
	// Still the old version (the replace never happened, or a rollback finished before clearing).
	called := false
	if err := New(h.deps).ConfirmOrRollback(context.Background(), func(context.Context) bool { called = true; return true }); err != nil {
		t.Fatal(err)
	}
	if called || exists(updatePath(pendingName)) {
		t.Fatalf("ready called %v; pending left %v", called, exists(updatePath(pendingName)))
	}
	if last, _ := readLast(); last == nil || last.Result != "failed" {
		t.Fatalf("last = %+v", last)
	}
}

func TestEarlyStartRollsBackAtSecondStartOfPendingVersion(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	// First start of the new binary (the exec after the swap): counted, no rollback.
	if err := New(next).EarlyStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("rolled back at the first start: %q", got)
	}
	// It died before ConfirmOrRollback finished; the service manager starts it again.
	if err := New(next).EarlyStart(context.Background()); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if bad, _ := isBad(newVersion); !bad || exists(updatePath(pendingName)) {
		t.Fatalf("bad %v, pending left %v", bad, exists(updatePath(pendingName)))
	}
	h.waitExit()
	// The restored old binary starts: EarlyStart has nothing to do.
	if err := New(h.deps).EarlyStart(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineConfirmsWithoutWaiting(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	if err := os.WriteFile(statedir.OfflineFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	next := h.deps
	next.Version = newVersion
	next.ReadyLimit = time.Hour
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if exists(updatePath(pendingName)) || h.read(h.binary) != "new binary bytes" {
		t.Fatal("offline machine not confirmed")
	}
	if bad, _ := isBad(newVersion); bad {
		t.Fatal("offline machine marked the version bad")
	}
}

func TestStagedVersionMismatchLeavesBinaryUntouched(t *testing.T) {
	h := setup(t, oldVersion)
	var staged string
	h.deps.VersionOf = func(_ context.Context, path string) (string, error) {
		staged = path
		return "2026.12.11.1", nil // not the release's version
	}
	if _, err := New(h.deps).Now(context.Background()); err == nil {
		t.Fatal("swapped in a binary whose version check failed")
	}
	if filepath.Dir(staged) != filepath.Dir(h.binary) {
		t.Fatalf("staged at %s, not beside %s", staged, h.binary)
	}
	if exists(staged) || h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) {
		t.Fatal("version-check failure left a change behind")
	}
}

func TestCheckBinaryRefusalStopsUpdate(t *testing.T) {
	h := setup(t, oldVersion)
	h.deps.CheckBinary = func(string) error { return errors.New("not root-owned") }
	if _, err := New(h.deps).Now(context.Background()); err == nil || h.source.fetches() != 0 {
		t.Fatalf("err %v, fetches %d", err, h.source.fetches())
	}
}

func TestNoRestartRefusesUpdate(t *testing.T) {
	h := setup(t, oldVersion)
	h.deps.Restart = nil
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrNoRestart) {
		t.Fatalf("err = %v", err)
	}
	if h.read(h.binary) != "old binary" {
		t.Fatal("binary changed")
	}
}

// A restart that cannot bring the new binary up (a disabled Windows service) refuses the update before anything is
// fetched or swapped, for pb update and a supplied build alike: the machine is never left offline.
func TestRestartBlockedRefusesUpdate(t *testing.T) {
	h := setup(t, oldVersion)
	blocked := errors.New("the Paperboat service is disabled")
	h.deps.RestartBlocked = func(context.Context) error { return blocked }
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, blocked) || h.source.fetches() != 0 {
		t.Fatalf("err = %v, fetches %d", err, h.source.fetches())
	}
	if h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) {
		t.Fatal("a blocked update changed the installation")
	}
	h.reports(devVersion)
	h.refuse(suppliedFile(t, "supplied binary"), true, blocked)
}

func TestBadMarkDroppedOnceNewerVersionExists(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	if err := markBad("2026.12.9.5"); err != nil {
		t.Fatal(err)
	}
	if err := markBad(newVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := New(h.deps).automaticCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	bad, _ := readBad()
	if len(bad.Versions) != 1 || bad.Versions[0] != newVersion {
		t.Fatalf("bad = %v", bad.Versions)
	}
}

func TestNoPendingIsNoop(t *testing.T) {
	h := setup(t, oldVersion)
	if err := New(h.deps).ConfirmOrRollback(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

// automaticReady makes the next automatic check due: automatic on, a pending window for the running version.
func automaticReady(t *testing.T, version string) {
	t.Helper()
	settings := autoupdate.DefaultPreferences(true)
	if err := saveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if err := autoupdate.SaveMaintenanceState(updatePath(maintenanceName), settings, time.Now(), true, version); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticInstallsWhenDue(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || !result.Updated || result.Version != newVersion {
		t.Fatalf("result %+v, %v", result, err)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("binary = %q", got)
	}
	h.waitExit()
}

func TestAutomaticNeverRetriesBadVersion(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	if err := markBad(newVersion); err != nil {
		t.Fatal(err)
	}
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || result.Updated || h.source.fetches() != 0 {
		t.Fatalf("result %+v, %v, fetches %d", result, err, h.source.fetches())
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
}

func TestAutomaticWaitsWhileBusyThenGivesUp(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	probes := 0
	h.deps.Busy = func(context.Context) (bool, string, error) { probes++; return true, "ssh stream", nil }
	start := time.Now()
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || result.Updated || !result.Deferred {
		t.Fatalf("result %+v, %v", result, err)
	}
	if time.Since(start) < h.deps.BusyLimit || probes < 2 {
		t.Fatalf("did not wait: %v, %d probes", time.Since(start), probes)
	}
	if h.source.fetches() != 0 || h.read(h.binary) != "old binary" {
		t.Fatal("installed while busy")
	}
	if last, _ := readLast(); last == nil || last.Result != "waiting" {
		t.Fatalf("last = %+v", last)
	}
}

func TestAutomaticProceedsWhenBusyEnds(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	h.deps.BusyLimit = 5 * time.Second
	probes := 0
	h.deps.Busy = func(context.Context) (bool, string, error) { probes++; return probes < 3, "file transfer", nil }
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || !result.Updated || probes != 4 { // three while waiting, one right before the swap
		t.Fatalf("result %+v, %v, probes %d", result, err, probes)
	}
	h.waitExit()
}

// win-diff-3 F1b: work that starts while the automatic update downloads (after the idle check) defers the swap; the
// installed binary stays and the window stays pending, as the pre-L9 drain kept a transfer from being cut.
func TestAutomaticDefersWhenWorkStartsDuringTheDownload(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	probes := 0
	h.deps.Busy = func(context.Context) (bool, string, error) { probes++; return probes > 1, "file transfer", nil }
	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || result.Updated || !result.Deferred {
		t.Fatalf("result %+v, %v", result, err)
	}
	if h.source.fetches() == 0 || h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) {
		t.Fatal("swapped in while a transfer had started")
	}
	if last, _ := readLast(); last == nil || last.Result != "waiting" || !strings.Contains(last.Error, "file transfer") {
		t.Fatalf("last = %+v", last)
	}
	// A host child that says busy without a reason is named as waitIdle names it.
	probes = 0
	h.deps.Busy = func(context.Context) (bool, string, error) { probes++; return probes > 1, "", nil }
	if result, err := New(h.deps).automaticCheck(context.Background()); err != nil || !result.Deferred {
		t.Fatalf("no reason: %+v, %v", result, err)
	}
	if last, _ := readLast(); last == nil || !strings.Contains(last.Error, "an open session began") {
		t.Fatalf("last without a reason = %+v", last)
	}
}

func TestAutomaticDefersWhenNotEligibleOrSignedOut(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion)
	h.deps.Eligible = func(context.Context) bool { return false }
	if result, err := New(h.deps).automaticCheck(context.Background()); err != nil || !result.Deferred || h.source.fetches() != 0 {
		t.Fatalf("stopped machine: %+v %v", result, err)
	}
	h.deps.Eligible = nil // unwired: never eligible
	if result, err := New(h.deps).automaticCheck(context.Background()); err != nil || !result.Deferred || h.source.fetches() != 0 {
		t.Fatalf("no eligibility check: %+v %v", result, err)
	}
	h.deps.Eligible = func(context.Context) bool { return true }
	h.deps.MachineID = func(context.Context) (string, error) { return "", nil }
	if result, err := New(h.deps).automaticCheck(context.Background()); err != nil || !result.Deferred || h.source.fetches() != 0 {
		t.Fatalf("signed out: %+v %v", result, err)
	}
}

func TestAutomaticOffOnlyChecks(t *testing.T) {
	h := setup(t, oldVersion)
	if err := saveSettings(autoupdate.DefaultPreferences(false)); err != nil {
		t.Fatal(err)
	}
	updater := New(h.deps)
	result, err := updater.automaticCheck(context.Background())
	if err != nil || result.Updated || h.source.fetches() != 0 {
		t.Fatalf("result %+v %v", result, err)
	}
	raw, _ := updater.State()
	var state Status
	if err := json.Unmarshal(raw, &state); err != nil || state.Available != newVersion || state.Automatic {
		t.Fatalf("state %s %v", raw, err)
	}
}

// S11/P3 (e2e update matrix): the release server is unreachable at the maintenance window, either since before it or
// from a retime a few minutes ahead (pb update settings --time) made while offline. The offline check at the window
// keeps it due, and the first check once the server answers installs; it used to record the window as done and wait
// for tomorrow. A retime to a time already passed today still waits for tomorrow.
func TestAutomaticOfflineWindowInstallsOnceOnline(t *testing.T) {
	day := func(hour, minute int) time.Time { return time.Date(2026, 12, 10, hour, minute, 0, 0, time.Local) }
	offline := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for _, retimed := range []bool{true, false} {
		h := setup(t, oldVersion)
		now := day(7, 0)
		h.deps.Now = func() time.Time { return now }
		updater := New(h.deps)
		current.Store(updater)
		t.Cleanup(func() { current.Store(nil) })
		window := autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: true, LocalTime: "07:19"}
		h.source.err = offline
		if retimed {
			now = day(7, 16)
			if err := saveSettings(window); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := autoupdate.SavePreferences(updatePath(settingsName), window); err != nil {
				t.Fatal(err)
			}
			if _, err := updater.automaticCheck(context.Background()); !errors.Is(err, offline) {
				t.Fatalf("offline check before the window: %v", err)
			}
		}
		now = day(7, 19).Add(30 * time.Second)
		if result, err := updater.automaticCheck(context.Background()); !errors.Is(err, offline) || result.Updated {
			t.Fatalf("retimed %v: offline check at the window: %+v, %v", retimed, result, err)
		}
		now, h.source.err = day(7, 25), nil
		if result, err := updater.automaticCheck(context.Background()); err != nil || !result.Updated || result.Version != newVersion {
			t.Fatalf("retimed %v: first check back online: %+v, %v; want %s installed", retimed, result, err, newVersion)
		}
		h.waitExit()
	}

	h := setup(t, oldVersion)
	now := day(10, 0)
	h.deps.Now = func() time.Time { return now }
	updater := New(h.deps)
	current.Store(updater)
	if err := saveSettings(autoupdate.Preferences{Schema: autoupdate.PreferencesSchema, Enabled: true, LocalTime: "09:00"}); err != nil {
		t.Fatal(err)
	}
	now = day(10, 1)
	if result, err := updater.automaticCheck(context.Background()); err != nil || result.Updated || h.source.fetches() != 0 {
		t.Fatalf("retimed to a time passed today: %+v, %v, %d fetches; want no install until tomorrow", result, err, h.source.fetches())
	}
}

func TestNowWithoutMachineIDUsesRootCohortID(t *testing.T) {
	h := setup(t, oldVersion)
	h.deps.MachineID = nil
	var got string
	h.deps.NewSource = func(id string) (Source, error) { got = id; return h.source, nil }
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	again, err := cohortID()
	if err != nil || got == "" || got != again {
		t.Fatalf("cohort id %q then %q, %v", got, again, err)
	}
	h.waitExit()
}

func TestUnsupportedRefusesNow(t *testing.T) {
	h := setup(t, oldVersion)
	h.deps.Supported = func() error { return ErrUnsupported }
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
	if err := New(h.deps).Run(context.Background()); err != nil {
		t.Fatalf("Run = %v", err)
	}
}

func TestConcurrentApplyRefused(t *testing.T) {
	h := setup(t, oldVersion)
	updater := New(h.deps)
	updater.mu.Lock()
	defer updater.mu.Unlock()
	if _, err := updater.Now(context.Background()); !errors.Is(err, ErrInProgress) {
		t.Fatalf("err = %v", err)
	}
}

func TestReleaseForOtherPlatformRefused(t *testing.T) {
	h := setup(t, oldVersion)
	h.source.release.Platform = "plan9"
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("err = %v", err)
	}
	if h.source.fetches() != 0 {
		t.Fatal("fetched a release for another platform")
	}
}

func TestCompareVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"2026.12.9.1", "2026.12.10.1", -1}, {"2026.12.10.1", "2026.12.10.1", 0}, {"dev", "2026.1.1.1", -1}, {"2026.1.1.2", "2026.1.1.1", 1}} {
		if got := compareVersion(c.a, c.b); got != c.want {
			t.Errorf("compareVersion(%s,%s) = %d", c.a, c.b, got)
		}
	}
}
