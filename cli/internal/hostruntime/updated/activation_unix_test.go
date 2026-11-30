//go:build darwin || linux

package updated

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	nativeService "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

func TestUnixParticipantReadinessPreservesUsableBaseline(t *testing.T) {
	ready := UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 2}
	offline := UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", ControlPlaneUnavailableOnly: true}
	cases := []struct {
		name            string
		baseline, probe UnixParticipantProbe
		inventory, ok   bool
	}{
		{"connected", ready, ready, true, true},
		{"connected cannot become empty offline", ready, offline, true, false},
		{"empty offline remains locally usable", offline, offline, false, true},
		{"empty offline recovers online", offline, ready, false, true},
		{"other degradation is not readiness", offline, UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded"}, false, false},
		{"cached inventory must recover", UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2, ControlPlaneUnavailableOnly: true}, offline, true, false},
		// The control plane refusing an out-of-date client (426) looks like this; the update is the cure.
		{"cached inventory behind an unreachable control plane can still be updated", UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2, ControlPlaneUnavailableOnly: true}, UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2, ControlPlaneUnavailableOnly: true}, true, true},
		{"unhealthy for a local reason can still be updated", UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2}, UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2}, true, true},
		{"unhealthy for a local reason recovers", UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2}, ready, true, true},
		{"unhealthy still needs the new daemon version", UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2}, UnixParticipantProbe{Running: true, Version: "0", UpdaterVersion: "1", State: "degraded", Machines: 2}, true, false},
		{"unhealthy still needs a running daemon", UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 2}, UnixParticipantProbe{UpdaterVersion: "1"}, true, false},
		{"wrong daemon version", ready, UnixParticipantProbe{Running: true, Version: "0", UpdaterVersion: "1", State: "ready"}, true, false},
		{"wrong ordinary updater version", ready, UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "0", State: "ready"}, true, false},
		{"stopped daemon stays stopped", UnixParticipantProbe{}, UnixParticipantProbe{UpdaterVersion: "1"}, false, true},
		{"stopped daemon still requires updater", UnixParticipantProbe{}, UnixParticipantProbe{}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := unixParticipantReady(tc.probe, "1", tc.baseline, tc.inventory)
			if (err == nil) != tc.ok {
				t.Fatalf("readiness=%v, want usable=%v", err, tc.ok)
			}
		})
	}
}

type participantFixture struct {
	probe    UnixParticipantProbe
	restarts int
	probeErr error
	open     liveconnections.Counts
	openErr  error
}

func (p *participantFixture) OpenConnections(context.Context) (liveconnections.Counts, error) {
	return p.open, p.openErr
}

func (p *participantFixture) Probe(context.Context) (UnixParticipantProbe, error) {
	return p.probe, p.probeErr
}
func (p *participantFixture) Restart(context.Context) error { p.restarts++; return nil }

type controllerFixture struct {
	retireErr error
	installs  int
}

func (c *controllerFixture) Install(context.Context, string, map[string]string) error {
	c.installs++
	return nil
}
func (c *controllerFixture) Retire(context.Context) error { return c.retireErr }

type gateFixture struct {
	started, stopped chan struct{}
	active           func(context.Context) error
	rollbacks        int
	drains           int
	drainErr         error
}

func (g *gateFixture) Candidate(context.Context, workerupdate.GateRequest) error { return nil }
func (g *gateFixture) Drain(context.Context, workerupdate.GateRequest) error {
	g.drains++
	return g.drainErr
}
func (g *gateFixture) Commit(context.Context, workerupdate.GateRequest) error { return nil }
func (g *gateFixture) Rollback(context.Context, workerupdate.GateRequest) error {
	g.rollbacks++
	return nil
}
func (g *gateFixture) Active(ctx context.Context, _ workerupdate.GateRequest) error {
	if g.started != nil {
		close(g.started)
	}
	if g.stopped != nil {
		defer close(g.stopped)
	}
	return g.active(ctx)
}

func TestUnixHandoffProtectedPersistenceAndExclusiveOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected production state requires root; exercised by bounded root test executable")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := unixActivationLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := unixActivationLock(root); !errors.Is(err, ErrActivationPending) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("concurrent owner accepted: %v", err)
	}
	lock.Close()
	lock, err = unixActivationLock(root)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	content := []byte("verified previous release fixture")
	digest := sha256.Sum256(content)
	previous := workerupdate.Release{Version: "1.2.3.4", SHA256: hex.EncodeToString(digest[:]), Length: int64(len(content))}
	handoff := &unixActivationHandoff{Schema: unixHandoffSchema, ApprovalID: strings.Repeat("a", 64), Previous: previous, Candidate: "1.2.3.5", Baseline: UnixParticipantProbe{Running: true, State: "ready"}, RequireInventory: true, ActiveTerminalBusy: true, BusyRequiredVersion: "1.2.3.5", BusyNextCheckAt: time.Now().UTC().Add(5 * time.Minute)}
	if err := writeUnixHandoff(root, handoff); err != nil {
		t.Fatal(err)
	}
	loaded, err := readUnixHandoff(root)
	if err != nil || loaded.Candidate != handoff.Candidate || !loaded.RequireInventory || !loaded.ActiveTerminalBusy || loaded.BusyRequiredVersion != handoff.Candidate {
		t.Fatalf("durable handoff=%#v %v", loaded, err)
	}
	binary := filepath.Join(root, "installed")
	if err := os.WriteFile(binary, content, 0700); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(root, "activation", "pb")
	if err := verifiedUnixHelper(binary, helper, previous); err != nil {
		t.Fatal(err)
	}
	if err := verifyUnixExecutable(helper, previous); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("tampered previous release fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := verifiedUnixHelper(binary, helper, previous); !errors.Is(err, workerupdate.ErrInvalidRelease) {
		t.Fatalf("accepted untrusted helper: %v", err)
	}
	if err := verifyUnixExecutable(helper, previous); err != nil {
		t.Fatalf("failed preparation destroyed known helper: %v", err)
	}
	if err := os.Chmod(unixHandoffPath(root), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readUnixHandoff(root); err == nil {
		t.Fatal("accepted unprotected handoff")
	}
	if err := os.Chmod(unixHandoffPath(root), 0600); err != nil {
		t.Fatal(err)
	}
	retirementErr := errors.New("native helper retirement failed")
	if err := retireUnixHandoff(context.Background(), root, &controllerFixture{retireErr: retirementErr}); !errors.Is(err, retirementErr) {
		t.Fatalf("retirement=%v", err)
	}
	if _, err := readUnixHandoff(root); err != nil {
		t.Fatalf("retirement failure lost recovery marker: %v", err)
	}
	if err := verifyUnixExecutable(helper, previous); err != nil {
		t.Fatalf("retirement failure lost recovery executable: %v", err)
	}
	if err := retireUnixHandoff(context.Background(), root, &controllerFixture{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(helper); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("helper remains after retirement: %v", err)
	}
}

func TestOrdinaryUnixHandoffOmitsActiveTerminalBlockFields(t *testing.T) {
	body, err := json.Marshal(unixActivationHandoff{})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"active_terminal_busy", "busy_required_version", "busy_next_check_at"} {
		if strings.Contains(string(body), `"`+field+`"`) {
			t.Fatalf("ordinary handoff contains %q: %s", field, body)
		}
	}
}

func TestDeferredManualUpdateSurvivesRestartAndAutomaticRetry(t *testing.T) {
	journal := updateflow.Journal{BlockedReason: autoupdate.BlockedActiveTerminalSessions, RequiredVersion: "15", DeferredManual: true}
	encoded, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	journal = updateflow.Journal{}
	if err = json.Unmarshal(encoded, &journal); err != nil {
		t.Fatal(err)
	}
	automaticCalls, manualCalls := 0, 0
	automatic := func(context.Context) (workerupdate.Release, bool, error) {
		automaticCalls++
		return workerupdate.Release{}, false, nil
	}
	explicit := func(context.Context) (workerupdate.Release, bool, error) {
		manualCalls++
		return workerupdate.Release{Version: "15"}, true, nil
	}
	now := time.Now().UTC()
	busy := true
	scheduler, err := autoupdate.New(autoupdate.Config{Now: func() time.Time { return now }, Check: func(ctx context.Context) (autoupdate.Result, error) {
		release, found, manual, e := resolveQueuedRelease(ctx, false, journal, automatic, explicit)
		if e != nil {
			return autoupdate.Result{}, e
		}
		if !found || !manual {
			return autoupdate.Result{}, errors.New("manual retry intent lost")
		}
		if busy {
			return autoupdate.Result{Version: "14"}, &autoupdate.ActiveTerminalSessionsError{RequiredVersion: release.Version}
		}
		return autoupdate.Result{Version: release.Version, Updated: true}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = scheduler.SeedBlockedActiveTerminalSessions("15", now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err = scheduler.CheckNow(context.Background())
		var blocked *autoupdate.ActiveTerminalSessionsError
		if !errors.As(err, &blocked) || scheduler.Snapshot().RequiredVersion != "15" {
			t.Fatal("busy intent lost")
		}
		now = now.Add(autoupdate.DefaultRetryFloor)
	}
	busy = false
	if _, err = scheduler.CheckNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := scheduler.Snapshot(); state.RequiredVersion != "" || state.BlockedReason != "" || !state.Updated {
		t.Fatalf("activation did not clear intent: %+v", state)
	}
	if automaticCalls != 0 || manualCalls != 3 {
		t.Fatalf("resolver calls automatic=%d manual=%d", automaticCalls, manualCalls)
	}
	journal.DeferredManual = false
	_, found, manual, err := resolveQueuedRelease(context.Background(), false, journal, automatic, explicit)
	if err != nil || found || manual || automaticCalls != 1 {
		t.Fatal("automatic request bypassed cohort")
	}
}

func TestDeferredManualUpdateStillRequiresCurrentExactSignedRelease(t *testing.T) {
	journal := updateflow.Journal{BlockedReason: autoupdate.BlockedActiveTerminalSessions, RequiredVersion: "15", DeferredManual: true}
	for _, candidate := range []string{"", "16"} {
		resolver := func(context.Context) (workerupdate.Release, bool, error) {
			return workerupdate.Release{Version: candidate}, candidate != "", nil
		}
		if _, _, _, err := resolveQueuedRelease(context.Background(), false, journal, resolver, resolver); err == nil {
			t.Fatal("missing/replaced signed release accepted")
		}
	}
}

func TestUnixQueuedForcePromotionPreservesDurableIntent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires isolated root-owned activation state")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := unixActivationLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	approval := strings.Repeat("a", 64)
	h := &unixActivationHandoff{Schema: unixHandoffSchema, Previous: workerupdate.Release{Version: "1.2.3.4", Length: 1, SHA256: strings.Repeat("c", 64)}, Candidate: "1.2.3.5", ApprovalID: approval}
	if err := writeUnixHandoff(root, h); err != nil {
		t.Fatal(err)
	}
	if err := authorizeUnixHandoffForce(root, h, strings.Repeat("b", 64), true); !errors.Is(err, ErrCandidateChanged) {
		t.Fatalf("different candidate: %v", err)
	}
	if err := authorizeUnixHandoffForce(root, h, approval, true); err != nil {
		t.Fatal(err)
	}
	persisted, err := readUnixHandoff(root)
	if err != nil || !persisted.Force || !persisted.Manual {
		t.Fatalf("promotion=%+v err=%v", persisted, err)
	}
	if err := authorizeUnixHandoffForce(root, h, approval, false); err != nil {
		t.Fatal(err)
	}
	persisted, err = readUnixHandoff(root)
	if err != nil || !persisted.Force {
		t.Fatalf("ordinary retry cleared grant: %+v %v", persisted, err)
	}
	h.Force = false
	h.Started = true
	if err := writeUnixHandoff(root, h); err != nil {
		t.Fatal(err)
	}
	if err := authorizeUnixHandoffForce(root, h, approval, true); !errors.Is(err, ErrActivationPending) {
		t.Fatalf("started intent escalated: %v", err)
	}
	persisted, err = readUnixHandoff(root)
	if err != nil || persisted.Force {
		t.Fatalf("started intent changed: %+v %v", persisted, err)
	}
}

func TestLegacyRollbackRequiresDurableExactPriorSource(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected handoff requires root")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	previous := workerupdate.Release{Version: "1.2.3.4", Platform: runtime.GOOS, Architecture: runtime.GOARCH, SHA256: strings.Repeat("a", 64), Length: 42}
	handoff := &unixActivationHandoff{Schema: unixHandoffSchema, ApprovalID: strings.Repeat("a", 64), Previous: previous, Candidate: "1.2.3.5", OwnerProvenanceRecorded: true}
	if err := writeUnixHandoff(root, handoff); err != nil {
		t.Fatal(err)
	}
	legacy, err := UnixLegacyRollback(root, previous)
	if err != nil || !legacy {
		t.Fatalf("original rollback=%v %v", legacy, err)
	}
	changed := previous
	changed.SHA256 = strings.Repeat("b", 64)
	legacy, err = UnixLegacyRollback(root, changed)
	if err != nil || legacy {
		t.Fatalf("changed bytes accepted=%v %v", legacy, err)
	}
	handoff.PriorOwnerRecorded = true
	if err := writeUnixHandoff(root, handoff); err != nil {
		t.Fatal(err)
	}
	legacy, err = UnixLegacyRollback(root, previous)
	if err != nil || legacy {
		t.Fatalf("independent prior accepted as legacy=%v %v", legacy, err)
	}
	handoff.PriorOwnerRecorded = false
	handoff.OwnerProvenanceRecorded = false
	if err := writeUnixHandoff(root, handoff); err != nil {
		t.Fatal(err)
	}
	legacy, err = UnixLegacyRollback(root, previous)
	if err != nil || legacy {
		t.Fatalf("unproven prior accepted=%v %v", legacy, err)
	}
}

// The routing daemon is independent of hostd/updater. Native byte replacement
// alone must not satisfy readiness, and signed-health failure must put that
// daemon back on the verified old bytes after native restoration.
func TestPreparedNativeActivationUpdatesAndRestoresRoutingDaemon(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires protected activation custody")
	}
	for _, mode := range []string{"healthy", "guard handover", "before native validation", "health rejected", "canceled health", "native recovery pending", "native roles recovery pending"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			oldImage, err := os.ReadFile(executable)
			if err != nil {
				t.Fatal(err)
			}
			newImage := append(append([]byte(nil), oldImage...), 1)
			binary := filepath.Join(root, "pb")
			if err = os.WriteFile(binary, oldImage, 0700); err != nil {
				t.Fatal(err)
			}
			previous, err := installsource.Inspect(binary, "2026.10.13.1", installsource.Official)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(binary, newImage, 0700); err != nil {
				t.Fatal(err)
			}
			next, err := installsource.Inspect(binary, "2026.10.13.2", installsource.Official)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(binary, oldImage, 0700); err != nil {
				t.Fatal(err)
			}
			oldRelease, err := workerupdate.InstalledBaseline(previous, binary)
			if err != nil {
				t.Fatal(err)
			}
			baseline := UnixParticipantProbe{Running: true, Version: previous.Version, UpdaterVersion: previous.Version, State: "ready", Machines: 1}
			handoff := &unixActivationHandoff{Schema: unixHandoffSchema, Previous: oldRelease, Candidate: next.Version, ApprovalID: strings.Repeat("a", 64), Baseline: baseline, RequireInventory: true, RecoveryTimeout: time.Second, Started: true, ParticipantsTouched: true}
			if err = writeUnixHandoff(root, handoff); err != nil {
				t.Fatal(err)
			}
			routing := &preparedRoutingFixture{binary: binary, old: previous, next: next, process: previous.Version, updater: previous.Version}
			installed := previous
			failure := errors.New("signed health rejected")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			service := &Service{config: Config{StateRoot: root, Binary: binary, Active: oldRelease, Participants: routing, LoadInstalledSource: func() (installsource.Source, error) { return installed, nil }}}
			service.config.ApplyPrepared = func(nativeCtx context.Context, candidate workerupdate.PreparedActivation) (installsource.Source, error) {
				if err := os.WriteFile(binary, newImage, 0700); err != nil {
					t.Fatal(err)
				}
				if candidate.Stage == nil {
					t.Fatal("routing daemon startup was deferred until after native cutover")
				}
				if mode == "guard handover" {
					// The cutover restarted the machine guard; the old daemon reconnects within a few probes.
					routing.degraded = 3
				}
				if err := candidate.Stage(nativeCtx); err != nil {
					return installsource.Source{}, err
				}
				if routing.process != next.Version {
					t.Fatal("routing daemon startup was deferred until after native cutover")
				}

				if mode == "before native validation" {
					if err := os.WriteFile(binary, oldImage, 0700); err != nil {
						t.Fatal(err)
					}
					return installsource.Source{}, failure
				}
				if err := candidate.Prepare(nativeCtx); err != nil {
					return installsource.Source{}, err
				}

				routing.updater = next.Version

				err := candidate.Validate(nativeCtx)
				if err != nil {
					if mode != "native recovery pending" {
						routing.updater = previous.Version
						if err := os.WriteFile(binary, oldImage, 0700); err != nil {
							t.Fatal(err)
						}
					}
					if mode == "native roles recovery pending" {
						err = errors.Join(err, nativeService.ErrLifecycleUncertain)
					}
					return installsource.Source{}, err
				}
				installed = next
				return next, nil
			}
			committed, err := service.applyPrepared(ctx, workerupdate.PreparedActivation{Source: next, Prepare: func(context.Context) error { return nil }, Validate: func(context.Context) error {
				if routing.process != next.Version {
					t.Fatal("signed health observed old routing daemon")
				}
				if installed != previous {
					t.Fatal("source committed before signed health")
				}
				if mode == "canceled health" {
					cancel()
					return context.Canceled
				}
				if mode != "healthy" && mode != "guard handover" {
					return failure
				}
				return nil
			}})
			if mode == "healthy" || mode == "guard handover" {
				if err != nil || committed != next || routing.process != next.Version {
					t.Fatal("native success left old routing daemon", err)
				}
				if err = next.Verify(binary); err != nil {
					t.Fatal(err)
				}
				return
			}
			if mode == "canceled health" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal("cancellation cause lost", err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatal("health failure cause lost", err)
			}
			if mode == "native recovery pending" || mode == "native roles recovery pending" {
				if !errors.Is(err, workerupdate.ErrBlocked) || routing.process != next.Version || committed != (installsource.Source{}) {
					t.Fatal("unverified native recovery restarted old routing daemon", err)
				}
				return
			}
			if committed != previous {
				t.Fatal("verified completed restoration omitted prior source proof", err)
			}
			if routing.process != previous.Version || installed != previous {
				t.Fatal("routing compensation failed", err)
			}
			if err = previous.Verify(binary); err != nil {
				t.Fatal("native fixture did not restore verified old bytes", err)
			}
		})
	}
}

func (p *preparedRoutingFixture) OpenConnections(context.Context) (liveconnections.Counts, error) {
	return liveconnections.Counts{}, nil
}

type preparedRoutingFixture struct {
	binary    string
	old, next installsource.Source
	process   string
	updater   string
	degraded  int // probes still answering degraded
}

func (p *preparedRoutingFixture) executableVersion() (string, error) {
	if p.old.Verify(p.binary) == nil {
		return p.old.Version, nil
	}
	if p.next.Verify(p.binary) == nil {
		return p.next.Version, nil
	}
	return "", workerupdate.ErrInvalidRelease
}
func (p *preparedRoutingFixture) Restart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	version, err := p.executableVersion()
	if err != nil {
		return err
	}
	p.process = version
	return nil
}
func (p *preparedRoutingFixture) Probe(ctx context.Context) (UnixParticipantProbe, error) {
	if err := ctx.Err(); err != nil {
		return UnixParticipantProbe{}, err
	}
	state := "ready"
	if p.degraded > 0 {
		p.degraded, state = p.degraded-1, "degraded"
	}
	return UnixParticipantProbe{Running: true, Version: p.process, UpdaterVersion: p.updater, State: state, Machines: 1}, nil
}

func TestUnixNativeRecoveryKeepsApprovalWhileQueuedWorkRechecksLatest(t *testing.T) {
	original := workerupdate.Release{Version: "2026.10.14.1", SHA256: strings.Repeat("a", 64), Length: 1, Platform: runtime.GOOS, Architecture: runtime.GOARCH, HostdAPIMin: 1, HostdAPIMax: 1, RuntimeAPIMin: 1, RuntimeAPIMax: 1}
	receipt, err := workerupdate.PreparedCandidateForRelease(original)
	if err != nil {
		t.Fatal(err)
	}
	newer := original
	newer.Version = "2026.10.14.2"
	revoked := errors.New("signed policy revoked")
	for _, tc := range []struct {
		name   string
		proof  bool
		denied string
		want   error
	}{
		{"queued started is not native proof", false, "", ErrCandidateChanged},
		{"protected native receipt resumes original", true, "", nil},
		{"candidate revoked", true, original.Version, revoked},
		{"previous revoked does not stop the finish", true, "2026.10.13.1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &unixActivationHandoff{ApprovalID: receipt.ID, Candidate: original.Version, Started: true, ParticipantsTouched: true, Previous: original}
			h.Previous.Version = "2026.10.13.1"
			resolutions := 0
			var authorized []string
			got, err := resolveUnixActivationRelease(context.Background(), h, original, tc.proof, func(context.Context) (workerupdate.Release, bool, error) { resolutions++; return newer, true, nil }, func(_ context.Context, v, p, a string) error {
				authorized = append(authorized, v)
				if v == tc.denied {
					return revoked
				}
				return nil
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("recovery=%v want=%v", err, tc.want)
			}
			if tc.proof && resolutions != 0 {
				t.Fatal("native recovery substituted latest candidate")
			}
			if !tc.proof && resolutions != 1 {
				t.Fatal("queued approval skipped current eligibility")
			}
			if tc.want == nil && (got.Version != original.Version || len(authorized) != 1 || authorized[0] != original.Version) {
				t.Fatal("recovery lost the original release or its fresh authorization, or authorized the version it restores")
			}
		})
	}
}

func TestPreparedNativeActivationStrengthensBaselineBeforeDrain(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected native handoff requires root")
	}
	for _, mode := range []string{"ready strengthens offline", "running strengthens stopped", "degraded established baseline refused", "committed retry skips prepare"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			image, err := os.ReadFile(executable)
			if err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(root, "pb")
			if err := os.WriteFile(binary, image, 0700); err != nil {
				t.Fatal(err)
			}
			previous, err := installsource.Inspect(binary, "2026.10.13.1", installsource.Official)
			if err != nil {
				t.Fatal(err)
			}
			release, err := workerupdate.InstalledBaseline(previous, binary)
			if err != nil {
				t.Fatal(err)
			}
			offline := UnixParticipantProbe{Running: true, Version: previous.Version, UpdaterVersion: previous.Version, State: "degraded", ControlPlaneUnavailableOnly: true}
			ready := UnixParticipantProbe{Running: true, Version: previous.Version, UpdaterVersion: previous.Version, State: "ready", Machines: 2}
			baseline, probe := offline, ready
			inventory := false
			if mode == "running strengthens stopped" {
				baseline = UnixParticipantProbe{UpdaterVersion: previous.Version}
			}
			if mode == "degraded established baseline refused" || mode == "committed retry skips prepare" {
				baseline, probe, inventory = ready, offline, true
			}
			h := &unixActivationHandoff{Schema: unixHandoffSchema, ApprovalID: strings.Repeat("a", 64), Previous: release, Candidate: "2026.10.13.2", Baseline: baseline, RequireInventory: inventory}
			if err := writeUnixHandoff(root, h); err != nil {
				t.Fatal(err)
			}
			prepares := 0
			service := &Service{config: Config{StateRoot: root, Binary: binary, Participants: &participantFixture{probe: probe}, LoadInstalledSource: func() (installsource.Source, error) { return previous, nil }}}
			next := previous
			next.Version = h.Candidate
			service.config.ApplyPrepared = func(ctx context.Context, c workerupdate.PreparedActivation) (installsource.Source, error) {
				if mode == "committed retry skips prepare" {
					return next, nil
				}
				if err := c.Stage(ctx); err != nil {
					return installsource.Source{}, err
				}
				if err := c.Prepare(ctx); err != nil {
					return installsource.Source{}, err
				}
				return next, nil
			}
			_, err = service.applyPrepared(context.Background(), workerupdate.PreparedActivation{Source: next, Prepare: func(context.Context) error {
				persisted, err := readUnixHandoff(root)
				if err != nil {
					t.Fatal(err)
				}
				if !persisted.Baseline.Running || !persisted.RequireInventory {
					t.Fatal("drain began before stronger baseline was durable")
				}
				prepares++
				return nil
			}, Validate: func(context.Context) error { return nil }})
			if mode == "degraded established baseline refused" {
				if !errors.Is(err, ErrParticipantReadiness) || prepares != 0 {
					t.Fatalf("degraded pre-drain=%v prepares=%d", err, prepares)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if mode == "committed retry skips prepare" {
				if prepares != 0 {
					t.Fatal("committed retry redrained participants")
				}
			} else if prepares != 1 {
				t.Fatal("native prepare was not called once")
			}
		})
	}
}

// An installation interrupted before its commit that native recovery restored to the previous
// version ends with the routing daemon restarted and ready on that version (luf26a).
func TestRecoveredPreviousInstallationRestartsTheDaemonOnIt(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected native handoff requires root")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	previous, err := installsource.Inspect(executable, "2026.10.25.1", installsource.Official)
	if err != nil {
		t.Fatal(err)
	}
	release, err := workerupdate.InstalledBaseline(previous, executable)
	if err != nil {
		t.Fatal(err)
	}
	ready := UnixParticipantProbe{Running: true, Version: previous.Version, UpdaterVersion: previous.Version, State: "ready"}
	h := &unixActivationHandoff{Schema: unixHandoffSchema, ApprovalID: strings.Repeat("a", 64), Previous: release, Candidate: "2026.10.26.0", Baseline: ready}
	if err := writeUnixHandoff(root, h); err != nil {
		t.Fatal(err)
	}
	participants := &participantFixture{probe: ready}
	service := &Service{config: Config{StateRoot: root, Participants: participants, RecoverPrepared: func(context.Context) (installsource.Source, error) { return previous, nil }}}
	committed, err := service.recoverPrepared(context.Background())
	if err != nil || committed != previous || participants.restarts != 1 {
		t.Fatalf("restored installation: %+v %v restarts=%d", committed, err, participants.restarts)
	}
	candidate := previous
	candidate.Version = h.Candidate
	service.config.RecoverPrepared = func(context.Context) (installsource.Source, error) { return candidate, nil }
	if committed, err = service.recoverPrepared(context.Background()); err != nil || committed != candidate || participants.restarts != 1 {
		t.Fatalf("committed candidate must not restart the daemon: %+v %v restarts=%d", committed, err, participants.restarts)
	}
}

// lockProbingController tries to take the activation lock from inside Retire, as a successor's
// queueActivationWithApproval does while the exiting helper is still retiring its handoff.
type lockProbingController struct {
	controllerFixture
	root  string
	probe error
}

func (c *lockProbingController) Retire(context.Context) error {
	lock, err := unixActivationLock(c.root)
	if lock != nil {
		lock.Close()
	}
	c.probe = err
	return nil
}

// A successor that took the lock between the helper's release and its retirement installed a new
// handoff while the old helper still looked Running, so nothing started it ("Activation: pending").
func TestActivationHelperHoldsTheLockWhileRetiring(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires protected activation custody")
	}
	for _, test := range []struct {
		name    string
		handoff *unixActivationHandoff
	}{
		{"no handoff", nil},
		{"automatic updates off", &unixActivationHandoff{Schema: unixHandoffSchema, Candidate: "2026.10.13.2", ApprovalID: strings.Repeat("a", 64), Previous: workerupdate.Release{Version: "2026.10.13.1", SHA256: strings.Repeat("b", 64), Length: 1}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			if test.handoff != nil {
				if err := writeUnixHandoff(root, test.handoff); err != nil {
					t.Fatal(err)
				}
			}
			controller := &lockProbingController{root: root}
			service := &Service{config: Config{StateRoot: root, ActivationController: controller}}
			if err := service.RunActivationHelper(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(controller.probe, ErrActivationPending) {
				t.Fatalf("a queue attempt during retirement got %v, want ErrActivationPending", controller.probe)
			}
			lock, err := unixActivationLock(root)
			if err != nil {
				t.Fatalf("the lock was not released after the helper returned: %v", err)
			}
			lock.Close()
		})
	}
}

type abandonerFixture struct{ unavailable, superseded, endedRevoked, recovered int }

func (f *abandonerFixture) AbandonUnavailableCandidate(context.Context) (bool, error) {
	f.unavailable++
	return true, nil
}
func (f *abandonerFixture) AbandonSupersededCandidate(context.Context) (bool, error) {
	f.superseded++
	return true, nil
}
func (f *abandonerFixture) EndRevokedCommittedCandidate(_ context.Context, committed installsource.Source) (bool, error) {
	if committed.Version != "2026.10.14.1" {
		return false, nil // not the candidate: it is not committed
	}
	f.endedRevoked++
	return true, nil
}
func (f *abandonerFixture) EndRecoveredCandidate(context.Context, installsource.Source) (bool, error) {
	f.recovered++
	return true, nil
}

// A resolve failure that a retry cannot fix (the candidate was superseded or revoked after approval) ends the
// attempt; before this the handoff stayed Started and repeated it on every helper restart. A refusal after native
// activation began (candidate or previous revoked) ends it only when the native owner already committed the
// candidate, so nothing half-replaced is left to recover; otherwise native recovery owns it. A transient error retries.
func TestDeterministicResolveFailuresEndTheAttemptButNativeOwnedAndTransientOnesDoNot(t *testing.T) {
	original := workerupdate.Release{Version: "2026.10.14.1", SHA256: strings.Repeat("a", 64), Length: 1, Platform: runtime.GOOS, Architecture: runtime.GOARCH, HostdAPIMin: 1, HostdAPIMax: 1, RuntimeAPIMin: 1, RuntimeAPIMax: 1}
	receipt, err := workerupdate.PreparedCandidateForRelease(original)
	if err != nil {
		t.Fatal(err)
	}
	handoff := func() *unixActivationHandoff {
		h := &unixActivationHandoff{ApprovalID: receipt.ID, Candidate: original.Version, Started: true, Previous: original}
		h.Previous.Version = "2026.10.13.1"
		return h
	}
	deny := func(denied string) func(context.Context, string, string, string) error {
		return func(_ context.Context, v, _, _ string) error {
			if v == denied {
				return workerupdate.ErrReleaseRevoked
			}
			return nil
		}
	}
	resolveRevoked := func(context.Context) (workerupdate.Release, bool, error) {
		return workerupdate.Release{}, false, workerupdate.ErrReleaseRevoked
	}
	resolveNetwork := func(context.Context) (workerupdate.Release, bool, error) {
		return workerupdate.Release{}, false, errors.New("dial tcp: i/o timeout")
	}
	resolveNewer := func(context.Context) (workerupdate.Release, bool, error) {
		newer := original
		newer.Version = "2026.10.14.2"
		return newer, true, nil
	}
	committed := func() (installsource.Source, error) { return installsource.Source{Version: original.Version}, nil }
	uncommitted := func() (installsource.Source, error) { return installsource.Source{}, ErrInstallationPending }
	recoverTo := func(err error) recoverNativeAttempt {
		return func(context.Context) (installsource.Source, error) {
			return installsource.Source{Version: handoff().Previous.Version}, err
		}
	}
	for _, tc := range []struct {
		name      string
		native    bool
		resolve   func(context.Context) (workerupdate.Release, bool, error)
		authorize func(context.Context, string, string, string) error
		installed func() (installsource.Source, error)
		recover   recoverNativeAttempt
		want      abandonerFixture
		wantErr   bool
	}{
		{"candidate superseded", false, resolveNewer, deny(""), uncommitted, nil, abandonerFixture{superseded: 1}, false},
		{"candidate revoked before native activation", false, resolveRevoked, deny(""), uncommitted, nil, abandonerFixture{superseded: 1}, false},
		{"network error retries", false, resolveNetwork, deny(""), uncommitted, nil, abandonerFixture{}, false},
		{"candidate revoked after native commit", true, nil, deny(original.Version), committed, nil, abandonerFixture{endedRevoked: 1}, false},
		{"candidate revoked, native not committed: recovered and ended", true, nil, deny(original.Version), uncommitted, recoverTo(nil), abandonerFixture{recovered: 1}, false},
		{"candidate revoked, native not committed: recovery fails and retries", true, nil, deny(original.Version), uncommitted, recoverTo(errors.New("restart failed")), abandonerFixture{}, true},
		{"candidate revoked, installed source unreadable retries", true, nil, deny(original.Version), func() (installsource.Source, error) { return installsource.Source{}, errors.New("read failed") }, recoverTo(nil), abandonerFixture{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveUnixActivationRelease(context.Background(), handoff(), original, tc.native, tc.resolve, tc.authorize)
			if err == nil {
				t.Fatal("resolve succeeded")
			}
			f := &abandonerFixture{}
			abandoned, abandonErr := abandonCandidate(context.Background(), f, err, tc.installed, tc.recover)
			wantEnded := tc.want != abandonerFixture{}
			if (abandonErr != nil) != tc.wantErr || abandoned != wantEnded || *f != tc.want {
				t.Fatalf("abandoned=%v err=%v calls=%+v, want %+v for %v", abandoned, abandonErr, *f, tc.want, err)
			}
		})
	}
}

// Recovery restores the version that was running, so only the candidate's authorization decides whether the
// native attempt resumes; a revoked previous version does not stop it (it used to, and the helper then restarted
// on the same refusal forever).
func TestNativeAttemptResumesWhenOnlyThePreviousVersionIsRevoked(t *testing.T) {
	original := workerupdate.Release{Version: "2026.10.14.1", SHA256: strings.Repeat("a", 64), Length: 1, Platform: runtime.GOOS, Architecture: runtime.GOARCH, HostdAPIMin: 1, HostdAPIMax: 1, RuntimeAPIMin: 1, RuntimeAPIMax: 1}
	receipt, err := workerupdate.PreparedCandidateForRelease(original)
	if err != nil {
		t.Fatal(err)
	}
	h := &unixActivationHandoff{ApprovalID: receipt.ID, Candidate: original.Version, Started: true, Previous: original}
	h.Previous.Version = "2026.10.13.1"
	var authorized []string
	authorize := func(_ context.Context, v, _, _ string) error {
		authorized = append(authorized, v)
		if v == h.Previous.Version {
			return workerupdate.ErrReleaseRevoked
		}
		return nil
	}
	got, err := resolveUnixActivationRelease(context.Background(), h, original, true, nil, authorize)
	if err != nil || got.Version != original.Version || len(authorized) != 1 || authorized[0] != original.Version {
		t.Fatalf("native attempt with a revoked previous version: %+v %v authorized=%v", got, err, authorized)
	}
}

// An installation, repair or uninstall must not be blocked while an already committed update only retries its
// finish (the whole retry budget is ~30 minutes); any other handoff is left alone.
func TestReleaseCommittedUnixActivationFreesOnlyACommittedFinishRetry(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires protected activation custody")
	}
	approval := strings.Repeat("b", 64)
	for _, test := range []struct {
		name      string
		committed bool
	}{{"commit pending", true}, {"approved but not committed", false}} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			previous := workerupdate.Release{Version: "2026.10.13.1", SHA256: strings.Repeat("a", 64), Length: 1, Platform: runtime.GOOS, Architecture: runtime.GOARCH}
			if err := writeUnixHandoff(root, &unixActivationHandoff{Schema: unixHandoffSchema, Previous: previous, Candidate: "2026.10.13.2", ApprovalID: approval, Started: true}); err != nil {
				t.Fatal(err)
			}
			j := updateflow.Journal{Schema: updateflow.SchemaV1, TransactionID: "txn", BootID: "hostd", Stage: updateflow.StageAwaitingApproval, StageUpdatedAt: time.Now().UTC(),
				ActiveVersion: previous.Version, ActiveDigest: previous.SHA256, ActiveLength: 1, ActiveHostdAPIMin: 1, ActiveHostdAPIMax: 1, ActiveRuntimeAPIMin: 1, ActiveRuntimeAPIMax: 1,
				CandidateID: approval, ApprovedCandidateID: approval, ArtifactDigest: strings.Repeat("c", 64), ArtifactLength: 1, ArtifactPlatform: runtime.GOOS, ArtifactArchitecture: runtime.GOARCH,
				CandidateVersion: "2026.10.13.2", CandidateDigest: strings.Repeat("c", 64), CandidateLength: 1, StagedPath: filepath.Join(root, "staged"), NativeCommitted: test.committed}
			if test.committed {
				j.CommitAttempts, j.NextCommitRetry = 3, time.Now().Add(time.Minute).UTC()
			}
			journal := filepath.Join(root, "transaction.json")
			if err := updateflow.Write(journal, j, 0, 0); err != nil {
				t.Fatal(err)
			}
			released, err := ReleaseCommittedUnixActivation(context.Background(), root, &controllerFixture{})
			if err != nil || released != test.committed {
				t.Fatalf("released=%v err=%v", released, err)
			}
			handoff, _ := readUnixHandoff(root)
			_, journalErr := os.Stat(journal)
			if test.committed && (handoff != nil || !os.IsNotExist(journalErr)) {
				t.Fatalf("committed finish retry not cleared: handoff=%v journal=%v", handoff, journalErr)
			}
			if !test.committed && (handoff == nil || journalErr != nil) {
				t.Fatalf("an uncommitted approval was released: handoff=%v journal=%v", handoff, journalErr)
			}
		})
	}
}

// An activation interrupted mid stability window (helper killed, not committed) blocked uninstall at
// uninstall_recover for good (2026-11-26). Uninstall retires it whatever its stage; a refused retirement
// keeps the handoff so nothing is half-removed.
func TestUninstallRetiresAnUncommittedActivation(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires protected activation custody")
	}
	for _, retireErr := range []error{nil, errors.New("systemctl failed")} {
		root := t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		previous := workerupdate.Release{Version: "2026.10.13.1", SHA256: strings.Repeat("a", 64), Length: 1, Platform: runtime.GOOS, Architecture: runtime.GOARCH}
		if err := writeUnixHandoff(root, &unixActivationHandoff{Schema: unixHandoffSchema, Previous: previous, Candidate: "2026.10.13.2", ApprovalID: strings.Repeat("b", 64), Started: true, ParticipantsTouched: true}); err != nil {
			t.Fatal(err)
		}
		err := RetireUnixActivationForUninstall(context.Background(), root, &controllerFixture{retireErr: retireErr})
		handoff, _ := readUnixHandoff(root)
		if retireErr == nil && (err != nil || handoff != nil) {
			t.Fatalf("uninstall did not retire the interrupted activation: err=%v handoff=%v", err, handoff)
		}
		if retireErr != nil && (!errors.Is(err, retireErr) || handoff == nil) {
			t.Fatalf("failed retirement: err=%v handoff kept=%v", err, handoff != nil)
		}
	}
	empty := t.TempDir()
	if err := os.Chmod(empty, 0700); err != nil {
		t.Fatal(err)
	}
	if err := RetireUnixActivationForUninstall(context.Background(), empty, &controllerFixture{}); err != nil {
		t.Fatalf("no handoff: %v", err)
	}
}

// Every point at which an update can be interrupted, against every combination of signed policy refusing the
// candidate and the previous version, either finishes forward or ends the attempt: no cell may leave the helper
// restarting on the same refusal. A refused previous version never changes whether an attempt ends; the label
// (recovery_required) is MarkActiveRefused's, run when the helper finishes.
func TestEveryInterruptStageFinishesForwardOrEnds(t *testing.T) {
	original := workerupdate.Release{Version: "2026.10.14.1", SHA256: strings.Repeat("a", 64), Length: 1, Platform: runtime.GOOS, Architecture: runtime.GOARCH, HostdAPIMin: 1, HostdAPIMax: 1, RuntimeAPIMin: 1, RuntimeAPIMax: 1}
	receipt, err := workerupdate.PreparedCandidateForRelease(original)
	if err != nil {
		t.Fatal(err)
	}
	previousVersion := "2026.10.13.1"
	type stage struct {
		name      string
		native    bool
		installed func() (installsource.Source, error)
	}
	stages := []stage{
		{"before native activation", false, func() (installsource.Source, error) { return installsource.Source{}, ErrInstallationPending }},
		{"native replacement uncommitted", true, func() (installsource.Source, error) { return installsource.Source{}, ErrInstallationPending }},
		{"native replacement committed", true, func() (installsource.Source, error) { return installsource.Source{Version: original.Version}, nil }},
	}
	for _, st := range stages {
		for _, candidateRefused := range []bool{false, true} {
			for _, previousRefused := range []bool{false, true} {
				name := st.name + "/candidate refused=" + strconv.FormatBool(candidateRefused) + "/previous refused=" + strconv.FormatBool(previousRefused)
				t.Run(name, func(t *testing.T) {
					h := &unixActivationHandoff{ApprovalID: receipt.ID, Candidate: original.Version, Started: true, Previous: original}
					h.Previous.Version = previousVersion
					authorize := func(_ context.Context, v, _, _ string) error {
						if candidateRefused && v == original.Version || previousRefused && v == previousVersion {
							return workerupdate.ErrReleaseRevoked
						}
						return nil
					}
					resolve := func(context.Context) (workerupdate.Release, bool, error) {
						if candidateRefused {
							return workerupdate.Release{}, false, workerupdate.ErrReleaseRevoked
						}
						return original, true, nil
					}
					_, err := resolveUnixActivationRelease(context.Background(), h, original, st.native, resolve, authorize)
					if err == nil {
						if candidateRefused {
							t.Fatal("a refused candidate resumed")
						}
						return // finishes forward
					}
					recoverTo := func(context.Context) (installsource.Source, error) {
						return installsource.Source{Version: previousVersion}, nil
					}
					f := &abandonerFixture{}
					ended, abandonErr := abandonCandidate(context.Background(), f, err, st.installed, recoverTo)
					if abandonErr != nil || !ended {
						t.Fatalf("the attempt neither finishes nor ends: ended=%v err=%v cause=%v", ended, abandonErr, err)
					}
				})
			}
		}
	}
}

// A helper whose runs keep failing (a recovery that cannot complete, a restored daemon that never becomes ready)
// used to be restarted by its supervisor for ever, holding the handoff that blocks uninstall and later updates.
// Each failure now backs off, and the last allowed one ends the attempt: idle journal marked rollback_failed
// (recovery_required), handoff retired, so nothing is held. Runs of an attempt that never started are not counted.
func TestARepeatedlyFailingHelperBacksOffThenEndsTheAttempt(t *testing.T) {
	requireRoot(t)
	root, s, idle, _ := deadWriterFixture(t)
	approval := strings.Repeat("b", 64)
	handoff := &unixActivationHandoff{Schema: unixHandoffSchema, Previous: s.config.Active, Candidate: "2026.10.13.2", ApprovalID: approval, ParticipantsTouched: true}
	if err := writeUnixHandoff(root, handoff); err != nil {
		t.Fatal(err)
	}
	failed := idle
	failed.Stage, failed.CandidateID, failed.ApprovedCandidateID, failed.CandidateVersion = updateflow.StageAwaitingApproval, approval, approval, "2026.10.13.2"
	failed.ArtifactDigest, failed.ArtifactLength, failed.ArtifactPlatform, failed.ArtifactArchitecture = strings.Repeat("c", 64), 1, runtime.GOOS, runtime.GOARCH
	failed.CandidateDigest, failed.CandidateLength, failed.StagedPath = strings.Repeat("c", 64), 1, filepath.Join(root, "staged")
	if err := updateflow.Write(filepath.Join(root, "transaction.json"), failed, 0, 0); err != nil {
		t.Fatal(err)
	}
	manager := s.currentManager()
	if ended, err := s.noteActivationFailure(context.Background(), manager); ended || err != nil {
		t.Fatalf("a run of an attempt that never started was counted: %v %v", ended, err)
	}
	handoff.Started = true
	if err := writeUnixHandoff(root, handoff); err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for failures := 1; failures < maxActivationFailures; failures++ {
		if ended, err := s.noteActivationFailure(context.Background(), manager); ended || err != nil {
			t.Fatalf("failure %d ended the attempt early: %v %v", failures, ended, err)
		}
		got, err := readUnixHandoff(root)
		if err != nil || got == nil || got.Failures != failures || !got.NextAttemptAt.After(time.Now()) || got.NextAttemptAt.Before(last) {
			t.Fatalf("failure %d: handoff=%+v err=%v (no backoff, or it moves backwards from %v)", failures, got, err, last)
		}
		last = got.NextAttemptAt
	}
	if ended, err := s.noteActivationFailure(context.Background(), manager); !ended || err != nil {
		t.Fatalf("the last allowed failure did not end the attempt: %v %v", ended, err)
	}
	if got, err := readUnixHandoff(root); err != nil || got != nil {
		t.Fatalf("the handoff still holds uninstall and updates: %+v %v", got, err)
	}
	if _, active, err := UnixActivationActive(root, "", nil); err != nil || active {
		t.Fatalf("an activation is still active: %v %v", active, err)
	}
	journal, err := updateflow.Load(filepath.Join(root, "transaction.json"))
	if err != nil || journal.Stage != updateflow.StageIdle || journal.LastFailure != updateflow.FailureRollback || journal.CandidateVersion != "2026.10.13.2" {
		t.Fatalf("not a terminal recovery_required state: %+v %v", journal, err)
	}
	if state, err := manager.TransactionState(); err != nil || (ControlResponse{Status: "ok", Transaction: state}).UpdateHealth() != "recovery_required" {
		t.Fatalf("status does not report recovery_required: %+v %v", state, err)
	}
}

// An unknown policy answer (network down, metadata expired) when the helper finishes must not hide a revoked
// version for good: every later update check asks again, and records release_revoked once the answer is known.
func TestAnUnknownPolicyAnswerIsAskedAgainByTheNextCheck(t *testing.T) {
	requireRoot(t)
	_, s, _, _ := deadWriterFixture(t)
	manager := s.currentManager()
	answers := []error{errors.New("dial tcp: i/o timeout"), errors.New("metadata expired"), workerupdate.ErrReleaseRevoked}
	asked := 0
	s.authorize = func(context.Context, string, string, string) error { asked++; return answers[asked-1] }
	for i := 1; i <= 2; i++ {
		s.reevaluateActivePolicy(context.Background())
		if state, err := manager.TransactionState(); err != nil || state.Failure != updateflow.FailureNone {
			t.Fatalf("an unknown answer %d was taken for revoked: %+v %v", i, state, err)
		}
	}
	s.reevaluateActivePolicy(context.Background())
	state, err := manager.TransactionState()
	if err != nil || state.Failure != updateflow.FailureRevoked || (ControlResponse{Status: "ok", Transaction: state}).UpdateHealth() != "recovery_required" || asked != 3 {
		t.Fatalf("the known answer was not recorded: asked=%d %+v %v", asked, state, err)
	}
	s.reevaluateActivePolicy(context.Background())
	if asked != 3 {
		t.Fatalf("a terminal state was asked about again (%d lookups)", asked)
	}
}

// A rolled-back release is refused on a manual `pb update` too, not only on automatic updates; other versions pass.
func TestUnixQuarantinedReleaseRefusedEvenManually(t *testing.T) {
	state := workerupdate.TransactionState{Quarantined: true, CandidateVersion: "2026.11.30.2"}
	for _, manual := range []bool{false, true} {
		if err := unixReleaseQuarantined(state, "2026.11.30.2", manual); !errors.Is(err, workerupdate.ErrQuarantined) || controlErrorCode(err) != "release_quarantined" {
			t.Fatalf("manual=%v: %v", manual, err)
		}
		if err := unixReleaseQuarantined(state, "2026.12.01.1", manual); err != nil {
			t.Fatalf("newer release refused (manual=%v): %v", manual, err)
		}
	}
}
