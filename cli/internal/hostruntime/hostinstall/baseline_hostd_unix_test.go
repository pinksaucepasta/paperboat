//go:build darwin || linux

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/candidateoutput"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

type fakeBaselineHostd struct {
	registered, running bool
	startsRun           bool
	registers, starts   int
	exitAfter           int // inspections before a running hostd exits (0 = never)
	inspects            int
}

func (f *fakeBaselineHostd) Inspect(context.Context) (service.NativeControllerStatus, error) {
	f.inspects++
	if f.exitAfter > 0 && f.inspects >= f.exitAfter {
		f.running, f.exitAfter = false, 0
	}
	return service.NativeControllerStatus{Registered: f.registered, Running: f.running}, nil
}
func (f *fakeBaselineHostd) Register(context.Context) error {
	f.registers++
	f.registered = true
	return nil
}
func (f *fakeBaselineHostd) Start(context.Context) error {
	f.starts++
	if !f.registered {
		return errors.New("job not registered")
	}
	f.running = f.startsRun
	return nil
}

func withFakeBaselineHostd(t *testing.T, fake *fakeBaselineHostd) {
	t.Helper()
	oldNew, oldAttempts, oldWait, oldPoll, oldSettle := newBaselineHostd, baselineHostdAttempts, baselineHostdWait, baselineHostdPoll, baselineHostdSettle
	newBaselineHostd = func(Request, installPaths, installsource.Source, string) (baselineHostd, error) { return fake, nil }
	baselineHostdAttempts, baselineHostdWait, baselineHostdPoll, baselineHostdSettle = 2, 10*time.Millisecond, time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		newBaselineHostd, baselineHostdAttempts, baselineHostdWait, baselineHostdPoll, baselineHostdSettle = oldNew, oldAttempts, oldWait, oldPoll, oldSettle
	})
}

// G-25: launchd booted the baseline hostd out during the cutover; the rollback must re-register and start it,
// not return nil with no hostd running.
func TestRollbackReRegistersBootedOutBaselineHostd(t *testing.T) {
	fake := &fakeBaselineHostd{startsRun: true}
	withFakeBaselineHostd(t, fake)
	request := generationRequest("a")
	baseline := generationRequest("b").Source
	if err := startBaselineHostd(context.Background(), request, platformPaths(request.UID), &baseline); err != nil {
		t.Fatal(err)
	}
	if fake.registers != 1 || !fake.running {
		t.Fatalf("registers=%d running=%v", fake.registers, fake.running)
	}
}

// A same-source rollback restarts the generation the candidate step stopped.
func TestRollbackSameSourceRestartsStoppedHostd(t *testing.T) {
	fake := &fakeBaselineHostd{registered: true, startsRun: true}
	withFakeBaselineHostd(t, fake)
	request := generationRequest("a")
	if err := startBaselineHostd(context.Background(), request, platformPaths(request.UID), &request.Source); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 1 || !fake.running {
		t.Fatalf("starts=%d running=%v", fake.starts, fake.running)
	}
}

// A hostd that never comes up fails the rollback loudly so its journal stays for a retry.
func TestRollbackFailsWhileBaselineHostdStaysDown(t *testing.T) {
	fake := &fakeBaselineHostd{registered: true}
	withFakeBaselineHostd(t, fake)
	request := generationRequest("a")
	baseline := generationRequest("b").Source
	err := startBaselineHostd(context.Background(), request, platformPaths(request.UID), &baseline)
	if !errors.Is(err, errBaselineHostdDown) {
		t.Fatalf("err = %v", err)
	}
	if fake.starts != 2 {
		t.Fatalf("starts=%d, want a retry per attempt", fake.starts)
	}
}

// G-25: the baseline still showed as running when the rollback checked, then exited after its handover;
// the rollback must notice and start it again.
func TestRollbackRestartsBaselineHostdThatExitsAfterCheck(t *testing.T) {
	fake := &fakeBaselineHostd{registered: true, running: true, startsRun: true, exitAfter: 2}
	withFakeBaselineHostd(t, fake)
	request := generationRequest("a")
	baseline := generationRequest("b").Source
	if err := startBaselineHostd(context.Background(), request, platformPaths(request.UID), &baseline); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 1 || !fake.running {
		t.Fatalf("starts=%d running=%v", fake.starts, fake.running)
	}
}

// The periodic reconcile restarts a stopped or booted-out installed hostd and leaves a running one alone.
func TestEnsureInstalledHostdRestartsStoppedHostd(t *testing.T) {
	request := generationRequest("a")
	for _, fake := range []*fakeBaselineHostd{{startsRun: true}, {registered: true, startsRun: true}} {
		withFakeBaselineHostd(t, fake)
		if err := ensureInstalledHostd(context.Background(), request, platformPaths(request.UID)); err != nil {
			t.Fatal(err)
		}
		if !fake.running || fake.starts != 1 {
			t.Fatalf("running=%v starts=%d", fake.running, fake.starts)
		}
	}
	running := &fakeBaselineHostd{registered: true, running: true}
	withFakeBaselineHostd(t, running)
	if err := ensureInstalledHostd(context.Background(), request, platformPaths(request.UID)); err != nil || running.starts != 0 {
		t.Fatalf("err=%v starts=%d", err, running.starts)
	}
}

// A rollback keeps the failed candidate hostd's last output for the activation failure record.
func TestRollbackRecordsCandidateHostdOutput(t *testing.T) {
	old := candidateHostdOutput
	t.Cleanup(func() { candidateHostdOutput = old })
	candidateHostdOutput = func(context.Context, Request, string) ([]byte, error) {
		return []byte("starting\nfatal: listener handover refused\n"), nil
	}
	request := generationRequest("a")
	paths := platformPaths(request.UID)
	paths.updateState = t.TempDir()
	recordCandidateHostdOutput(context.Background(), request, paths)
	if got := candidateoutput.Read(paths.updateState); got != "starting\nfatal: listener handover refused" {
		t.Fatalf("recorded %q", got)
	}
}

func withShortCandidateGate(t *testing.T, probeErr error) {
	t.Helper()
	oldWait, oldStable, oldProbe := candidateHostdStartWait, candidateHostdStable, candidateHostdProbe
	candidateHostdStartWait, candidateHostdStable = 20*time.Millisecond, 10*time.Millisecond
	candidateHostdProbe = func(context.Context, string, string) error { return probeErr }
	t.Cleanup(func() {
		candidateHostdStartWait, candidateHostdStable, candidateHostdProbe = oldWait, oldStable, oldProbe
	})
}

// A candidate whose hostd exits at once fails the update gate even though the old hostd still answers the
// local endpoint during the handover (test Mac 12-01: reported updated, machine unreachable).
func TestUpdateGateRefusesCandidateHostdThatNeverRuns(t *testing.T) {
	withFakeBaselineHostd(t, &fakeBaselineHostd{registered: true})
	withShortCandidateGate(t, nil)
	request := generationRequest("a")
	if err := confirmCandidateHostd(context.Background(), request, platformPaths(request.UID), hostdParked(platformPaths(request.UID))); !errors.Is(err, errCandidateHostdDown) {
		t.Fatalf("err = %v", err)
	}
}

// A crash-looping candidate that is briefly running when first checked still fails the gate.
func TestUpdateGateRefusesCandidateHostdThatExits(t *testing.T) {
	withFakeBaselineHostd(t, &fakeBaselineHostd{registered: true, running: true, exitAfter: 3})
	withShortCandidateGate(t, nil)
	request := generationRequest("a")
	if err := confirmCandidateHostd(context.Background(), request, platformPaths(request.UID), hostdParked(platformPaths(request.UID))); !errors.Is(err, errCandidateHostdDown) {
		t.Fatalf("err = %v", err)
	}
}

// A running candidate passes only when the local endpoint answers.
func TestUpdateGateNeedsLocalEndpoint(t *testing.T) {
	request := generationRequest("a")
	withFakeBaselineHostd(t, &fakeBaselineHostd{registered: true, running: true})
	withShortCandidateGate(t, nil)
	if err := confirmCandidateHostd(context.Background(), request, platformPaths(request.UID), hostdParked(platformPaths(request.UID))); err != nil {
		t.Fatal(err)
	}
	withShortCandidateGate(t, errors.New("connection refused"))
	if err := confirmCandidateHostd(context.Background(), request, platformPaths(request.UID), hostdParked(platformPaths(request.UID))); !errors.Is(err, errCandidateHostdDown) {
		t.Fatalf("err = %v", err)
	}
}

// The gate every Unix update commits through (installWithIntent's validate) refuses a candidate whose hostd does not
// run, even when the daemon check and the carrier pass: dropping confirmCandidateHostd from it fails this test.
func TestUnixInstallGateRefusesStoppedCandidateHostd(t *testing.T) {
	withFakeBaselineHostd(t, &fakeBaselineHostd{registered: true})
	withShortCandidateGate(t, nil)
	request := generationRequest("a")
	ok := func(context.Context) error { return nil }
	if err := unixInstallGate(context.Background(), request, platformPaths(request.UID), false, ok, ok); !errors.Is(err, errCandidateHostdDown) {
		t.Fatalf("err = %v", err)
	}
	withFakeBaselineHostd(t, &fakeBaselineHostd{registered: true, running: true})
	if err := unixInstallGate(context.Background(), request, platformPaths(request.UID), false, nil, ok); err != nil {
		t.Fatalf("healthy candidate: %v", err)
	}
	carrierDown := errors.New("carrier not serving")
	if err := unixInstallGate(context.Background(), request, platformPaths(request.UID), false, nil, func(context.Context) error { return carrierDown }); !errors.Is(err, carrierDown) {
		t.Fatalf("carrier: %v", err)
	}
}

// A machine stopped by its owner (`pb stop`) updates and stays stopped: its candidate hostd parks and serves no
// healthz, so the gate takes the running generation alone (update matrix 12-05 S2/S5: every such update rolled back).
func TestUpdateGateAcceptsParkedCandidateHostd(t *testing.T) {
	withFakeBaselineHostd(t, &fakeBaselineHostd{registered: true, running: true})
	withShortCandidateGate(t, errors.New("healthz refused"))
	request := generationRequest("a")
	paths := platformPaths(request.UID)
	paths.hostdToken = filepath.Join(t.TempDir(), "hostd.token")
	if err := confirmCandidateHostd(context.Background(), request, paths, hostdParked(paths)); !errors.Is(err, errCandidateHostdDown) {
		t.Fatalf("serving candidate without healthz: err = %v", err)
	}
	flag := filepath.Join(filepath.Dir(paths.hostdToken), "hostd", hostdproto.OwnerStoppedFile)
	if err := os.MkdirAll(filepath.Dir(flag), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !hostdParked(paths) {
		t.Fatal("owner-stopped flag not seen")
	}
	if err := confirmCandidateHostd(context.Background(), request, paths, hostdParked(paths)); err != nil {
		t.Fatalf("parked candidate: err = %v", err)
	}
}
