//go:build windows

package hostdproto

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// covR3win04UpdateGateHandler is a settable fake gate: it records every call
// so a test can prove the server refused a commit before reaching the handler.
type covR3win04UpdateGateHandler struct {
	mu        sync.Mutex
	target    UpdateGateTargetBinding
	calls     int
	operation string
}

func (handler *covR3win04UpdateGateHandler) HandleUpdateGate(_ context.Context, request UpdateGateRequest) (UpdateGateResponse, error) {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	handler.calls++
	handler.operation = request.Operation
	return UpdateGateResponse{Target: handler.target}, nil
}

func (handler *covR3win04UpdateGateHandler) setTarget(target UpdateGateTargetBinding) {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	handler.target = target
}

func (handler *covR3win04UpdateGateHandler) snapshot() (int, string) {
	handler.mu.Lock()
	defer handler.mu.Unlock()
	return handler.calls, handler.operation
}

// covR3win04StartServer mirrors startWindowsNativeServer but keeps the Server
// so a test can assert admission (AcquireActive) and the startup fence.
func covR3win04StartServer(t *testing.T, config SocketConfig) (*Server, *Client) {
	t.Helper()
	server, err := NewServer(config)
	if err != nil {
		t.Fatalf("construct native named-pipe server: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	client, err := NewClient(config.SocketPath, config.Token, 3*time.Second, "")
	if err != nil {
		cancel()
		t.Fatalf("construct native named-pipe client: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		requestCtx, requestCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		_, requestErr := client.Active(requestCtx)
		requestCancel()
		if requestErr == nil {
			t.Cleanup(func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("stop native named-pipe server: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Errorf("native named-pipe server did not stop")
				}
			})
			return server, client
		}
	}
	cancel()
	t.Fatalf("native named-pipe server did not become ready: %v", <-done)
	return nil, nil
}

func covR3win04StartupFenced(server *Server) bool {
	server.controller.mu.Lock()
	defer server.controller.mu.Unlock()
	return server.controller.maintenancePending
}

func covR3win04ActivateWorker(t *testing.T, client *Client) Welcome {
	t.Helper()
	response, err := client.Request(context.Background(), Hello{WorkerID: "candidate", Version: "2026.08.18.3", APIMin: 1, APIMax: 1})
	if err != nil {
		t.Fatal(err)
	}
	welcome, ok := response.(*Welcome)
	if !ok {
		t.Fatalf("hello response=%T", response)
	}
	if _, err := client.Request(context.Background(), readyFor(*welcome)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Request(context.Background(), activateFor(*welcome)); err != nil {
		t.Fatal(err)
	}
	return *welcome
}

// The Windows gate branch must refuse an owner commit while the native source
// is uncommitted (without reaching the handler), refuse a commit whose handler
// target does not match the expected target, and clear the startup fence only
// on a matching commit after the verifier passes.
func TestCovR3Win04SocketUpdateGateCommitRefusesUncommittedStartup(t *testing.T) {
	config := windowsNativeSocketConfig(t)
	var committed atomic.Bool
	config.MaintenancePending = true
	config.VerifyMaintenanceCommitted = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !committed.Load() {
			return ErrMaintenanceBusy
		}
		return nil
	}
	target := UpdateGateTargetBinding{Scope: UpdateGateScopeStandalone, MachineID: "machine_01", FailureDomain: "standalone"}
	other := UpdateGateTargetBinding{Scope: UpdateGateScopeStandalone, MachineID: "machine_02", FailureDomain: "standalone"}
	handler := &covR3win04UpdateGateHandler{target: target}
	config.UpdateGate = handler
	server, client := covR3win04StartServer(t, config)

	base := UpdateGateRequest{TransactionID: "transaction_01", Version: "2026.10.13.1", ManifestSHA256: strings.Repeat("a", 64)}
	targetRequest := base
	targetRequest.Operation = UpdateGateTarget
	response, err := client.UpdateGate(context.Background(), targetRequest)
	if err != nil {
		t.Fatalf("target request: %v", err)
	}
	if response.Target != target {
		t.Fatalf("target = %+v, want %+v", response.Target, target)
	}
	if calls, operation := handler.snapshot(); calls != 1 || operation != UpdateGateTarget {
		t.Fatalf("handler calls=%d operation=%q, want 1 target", calls, operation)
	}

	commitRequest := base
	commitRequest.Operation = UpdateGateCommit
	commitRequest.ExpectedTarget = &target
	if _, err := client.UpdateGate(context.Background(), commitRequest); !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("uncommitted commit error=%v, want ErrMaintenanceBusy", err)
	}
	if calls, _ := handler.snapshot(); calls != 1 {
		t.Fatalf("handler was called for an uncommitted commit: calls=%d", calls)
	}
	if !covR3win04StartupFenced(server) {
		t.Fatal("uncommitted commit released the startup fence")
	}

	committed.Store(true)
	handler.setTarget(other)
	if _, err := client.UpdateGate(context.Background(), commitRequest); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("mismatched-target commit error=%v, want ErrInvalidFrame", err)
	}
	if calls, _ := handler.snapshot(); calls != 2 {
		t.Fatalf("handler calls=%d, want 2 for a verified commit attempt", calls)
	}
	if !covR3win04StartupFenced(server) {
		t.Fatal("mismatched-target commit released the startup fence")
	}

	handler.setTarget(target)
	response, err = client.UpdateGate(context.Background(), commitRequest)
	if err != nil {
		t.Fatalf("matching commit: %v", err)
	}
	if response.Target != target {
		t.Fatalf("commit target = %+v, want %+v", response.Target, target)
	}
	if covR3win04StartupFenced(server) {
		t.Fatal("matching commit left the startup fence in place")
	}
	if _, err := client.UpdateGate(context.Background(), commitRequest); err != nil {
		t.Fatalf("commit retry after fence release: %v", err)
	}
}

// PrepareMaintenance(false) must refuse while protected workloads run and
// reopen admission; PrepareMaintenance(true) must fence admission until
// AbortMaintenance reopens it.
func TestCovR3Win04SocketPrepareAndAbortMaintenance(t *testing.T) {
	config := windowsNativeSocketConfig(t)
	var protected atomic.Uint64
	protected.Store(1)
	config.Workloads = func() WorkloadStatus { return WorkloadStatus{Protected: protected.Load()} }
	server, client := covR3win04StartServer(t, config)
	welcome := covR3win04ActivateWorker(t, client)

	prepareCtx, cancelPrepare := context.WithTimeout(context.Background(), 10*time.Second)
	err := client.PrepareMaintenance(prepareCtx, false)
	cancelPrepare()
	if !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("unforced prepare with protected workloads error=%v, want ErrMaintenanceBusy", err)
	}
	release, err := server.AcquireActive(welcome.WorkerID, welcome.Epoch)
	if err != nil {
		t.Fatalf("refused prepare left admission fenced: %v", err)
	}
	release()

	prepareCtx, cancelPrepare = context.WithTimeout(context.Background(), 10*time.Second)
	err = client.PrepareMaintenance(prepareCtx, true)
	cancelPrepare()
	if err != nil {
		t.Fatalf("forced prepare: %v", err)
	}
	if _, err := server.AcquireActive(welcome.WorkerID, welcome.Epoch); !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("admission after successful prepare error=%v, want ErrMaintenanceBusy", err)
	}

	if err := client.AbortMaintenance(context.Background()); err != nil {
		t.Fatalf("abort maintenance: %v", err)
	}
	release, err = server.AcquireActive(welcome.WorkerID, welcome.Epoch)
	if err != nil {
		t.Fatalf("abort did not reopen admission: %v", err)
	}
	release()
}

// CompleteMaintenance must keep the startup fence while the verifier refuses,
// then clear it once the verifier passes; a retry after release stays nil.
func TestCovR3Win04SocketCompleteMaintenanceRefusesUntilVerifierPasses(t *testing.T) {
	config := windowsNativeSocketConfig(t)
	var committed atomic.Bool
	config.MaintenancePending = true
	config.VerifyMaintenanceCommitted = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !committed.Load() {
			return ErrMaintenanceBusy
		}
		return nil
	}
	server, client := covR3win04StartServer(t, config)

	if err := client.CompleteMaintenance(context.Background()); !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("uncommitted complete error=%v, want ErrMaintenanceBusy", err)
	}
	if !covR3win04StartupFenced(server) {
		t.Fatal("refused complete released the startup fence")
	}
	if err := client.CompleteMaintenance(context.Background()); !errors.Is(err, ErrMaintenanceBusy) {
		t.Fatalf("uncommitted complete retry error=%v, want ErrMaintenanceBusy", err)
	}

	committed.Store(true)
	if err := client.CompleteMaintenance(context.Background()); err != nil {
		t.Fatalf("verified complete: %v", err)
	}
	if covR3win04StartupFenced(server) {
		t.Fatal("verified complete left the startup fence in place")
	}
	if err := client.CompleteMaintenance(context.Background()); err != nil {
		t.Fatalf("complete retry after fence release: %v", err)
	}
}
