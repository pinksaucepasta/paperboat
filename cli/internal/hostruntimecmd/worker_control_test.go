//go:build darwin || linux || windows

package hostruntimecmd

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type registryWorker struct {
	ctx                                context.Context
	readyCalls, activeCalls, stopCalls int
	stopErr                            error
}

func (w *registryWorker) Ready(context.Context) (hostdproto.Status, error) {
	w.readyCalls++
	return hostdproto.Status{State: hostdproto.StateCandidate, WorkerID: "runtime-test", Epoch: 1, APIVersion: 1}, nil
}
func (w *registryWorker) Activate(context.Context) (hostdproto.Status, error) {
	w.activeCalls++
	return hostdproto.Status{State: hostdproto.StateActive, WorkerID: "runtime-test", Epoch: 1, APIVersion: 1}, nil
}
func (w *registryWorker) Stop(context.Context) error { w.stopCalls++; return w.stopErr }
func TestOwnedWorkersRetainsCommittedWorkerAcrossUpdaterCancellationAndRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	ownerCtx, cancelOwner := context.WithCancel(context.Background())
	defer cancelOwner()
	worker := &registryWorker{}
	starts := 0
	registry := newOwnedWorkers(ownerCtx, workerStartRequest{Executable: path, MutationsDisabled: true}, func(ctx context.Context, r workerStartRequest) (workerProcess, error) {
		starts++
		worker.ctx = ctx
		return worker, nil
	})
	request := hostdproto.WorkerControlRequest{Operation: "start", WorkerID: "runtime-test", Executable: path, Version: "test", APIMin: 1, APIMax: 1}
	helperCtx, cancelHelper := context.WithCancel(context.Background())
	for i := 0; i < 2; i++ {
		if _, err := registry.HandleWorkerControl(helperCtx, request); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"ready", "ready", "activate", "activate"} {
		if _, err := registry.HandleWorkerControl(helperCtx, hostdproto.WorkerControlRequest{Operation: op, WorkerID: request.WorkerID}); err != nil {
			t.Fatal(err)
		}
	}
	cancelHelper()
	if worker.ctx.Err() != nil || starts != 1 || worker.readyCalls != 1 || worker.activeCalls != 1 {
		t.Fatalf("ownership/retries starts=%d ready=%d active=%d context=%v", starts, worker.readyCalls, worker.activeCalls, worker.ctx.Err())
	}
	conflict := request
	conflict.Version = "different"
	if _, err := registry.HandleWorkerControl(ownerCtx, conflict); !errors.Is(err, hostdproto.ErrFenced) {
		t.Fatalf("conflicting launch=%v", err)
	}
	request.WorkerID = "unowned"
	request.Executable = filepath.Join(filepath.Dir(path), "arbitrary")
	if _, err := registry.HandleWorkerControl(ownerCtx, request); !errors.Is(err, hostdproto.ErrInvalidConfig) {
		t.Fatalf("arbitrary path=%v", err)
	}
	worker.stopErr = errors.New("not confirmed gone")
	if _, err := registry.HandleWorkerControl(ownerCtx, hostdproto.WorkerControlRequest{Operation: "stop_active"}); err == nil || registry.active == "" || len(registry.workers) != 1 {
		t.Fatalf("failed stop discarded ownership: %v", err)
	}
	worker.stopErr = nil
	for i := 0; i < 2; i++ {
		if _, err := registry.HandleWorkerControl(ownerCtx, hostdproto.WorkerControlRequest{Operation: "stop_active"}); err != nil {
			t.Fatal(err)
		}
	}
	if registry.active != "" || len(registry.workers) != 0 || worker.stopCalls != 2 {
		t.Fatalf("cleanup active=%s workers=%d stops=%d", registry.active, len(registry.workers), worker.stopCalls)
	}
}

type dyingWorker struct {
	registryWorker
	exited chan struct{}
}

func (w *dyingWorker) Exited() <-chan struct{} { return w.exited }
func (w *dyingWorker) ExitReason() string      { return "signal: killed; last output: boom" }
func (w *dyingWorker) Stop(context.Context) error {
	return nil
}

// Device finding: the Linux test machine runtime worker died around a server restart and hostd,
// which never waited on it, did not notice or restart it.
func TestOwnedWorkersReportAnActiveWorkerThatExitsUnstopped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	ownerCtx, cancelOwner := context.WithCancel(context.Background())
	defer cancelOwner()
	start := func(workerID string) (*ownedWorkers, *dyingWorker) {
		worker := &dyingWorker{exited: make(chan struct{})}
		registry := newOwnedWorkers(ownerCtx, workerStartRequest{Executable: path, MutationsDisabled: true}, func(context.Context, workerStartRequest) (workerProcess, error) { return worker, nil })
		for _, op := range []string{"start", "ready", "activate"} {
			if _, err := registry.HandleWorkerControl(ownerCtx, hostdproto.WorkerControlRequest{Operation: op, WorkerID: workerID, Executable: path, Version: "test", APIMin: 1, APIMax: 1}); err != nil {
				t.Fatal(err)
			}
		}
		return registry, worker
	}
	registry, worker := start("runtime-test")
	close(worker.exited)
	select {
	case err := <-registry.lost:
		if !errors.Is(err, errWorkerExited) || !strings.Contains(err.Error(), "last output: boom") {
			t.Fatalf("lost=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hostd was not told that its active worker exited")
	}

	registry, worker = start("runtime-test")
	if _, err := registry.HandleWorkerControl(ownerCtx, hostdproto.WorkerControlRequest{Operation: "stop", WorkerID: "runtime-test"}); err != nil {
		t.Fatal(err)
	}
	close(worker.exited)
	select {
	case err := <-registry.lost:
		t.Fatalf("a deliberate stop was reported as a failure: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
}

type drainingWorker struct {
	registryWorker
	drainCalls int
}

func (w *drainingWorker) Drain(context.Context) error { w.drainCalls++; return nil }

// TestOwnedWorkersDrainLetsActiveWorkerFinish: after a handover the active
// worker drains instead of the fast stop; it is no longer owned afterwards.
func TestOwnedWorkersDrainLetsActiveWorkerFinish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	worker := &drainingWorker{}
	registry := newOwnedWorkers(context.Background(), workerStartRequest{Executable: path, MutationsDisabled: true}, func(context.Context, workerStartRequest) (workerProcess, error) {
		return worker, nil
	})
	for _, op := range []string{"start", "ready", "activate"} {
		if _, err := registry.HandleWorkerControl(context.Background(), hostdproto.WorkerControlRequest{Operation: op, WorkerID: "runtime-test", Executable: path, Version: "test", APIMin: 1, APIMax: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if worker.drainCalls != 1 || worker.stopCalls != 0 || len(registry.workers) != 0 || registry.active != "" {
		t.Fatalf("drain=%d stop=%d workers=%d active=%q", worker.drainCalls, worker.stopCalls, len(registry.workers), registry.active)
	}
}

// Only the host child's own pb starts a worker: an update replaces that binary and restarts paperboatd, so the old
// per-component updater's rollback and staged slots (and their versioned paths) are refused, whatever the
// environment names.
func TestOwnedWorkersStartOnlyTheRunningBinary(t *testing.T) {
	dir := t.TempDir()
	running, other := filepath.Join(dir, "pb"), filepath.Join(dir, "pb.staged")
	versioned := filepath.Join(dir, "versions", "2", "pb")
	for _, path := range []string{running, other, versioned} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PAPERBOAT_BINARY_ROLLBACK", other)
	t.Setenv("PAPERBOAT_BINARY_STAGED", other)
	registry := newOwnedWorkers(t.Context(), workerStartRequest{Executable: running, MutationsDisabled: true}, func(context.Context, workerStartRequest) (workerProcess, error) {
		return &registryWorker{}, nil
	})
	for _, path := range []string{other, versioned} {
		request := hostdproto.WorkerControlRequest{Operation: "start", WorkerID: "w-" + filepath.Base(filepath.Dir(path)), Executable: path, Version: "2", APIMin: 1, APIMax: 1}
		if _, err := registry.HandleWorkerControl(t.Context(), request); !errors.Is(err, hostdproto.ErrInvalidConfig) {
			t.Fatalf("start of %s: %v, want refused", path, err)
		}
	}
	request := hostdproto.WorkerControlRequest{Operation: "start", WorkerID: "w", Executable: running, Version: "1", APIMin: 1, APIMax: 1}
	if _, err := registry.HandleWorkerControl(t.Context(), request); err != nil {
		t.Fatalf("start of the running binary: %v", err)
	}
}
