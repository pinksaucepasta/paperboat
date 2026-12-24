//go:build darwin || linux || windows

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

func standaloneGateRequest(operation string, target *hostdproto.UpdateGateTargetBinding) hostdproto.UpdateGateRequest {
	request := hostdproto.UpdateGateRequest{Operation: operation, TransactionID: "transaction_01", Version: "2026.09.02.2", ManifestSHA256: strings.Repeat("a", 64), ExpectedTarget: target}
	switch operation {
	case hostdproto.UpdateGateCandidate:
		request.Path, request.ExpectedStatus, request.Samples, request.TimeoutMillis = "/healthz", http.StatusOK, 2, 1000
	case hostdproto.UpdateGateDrain:
		request.PreviousVersion, request.TimeoutMillis = "2026.09.02.1", 1000
	case hostdproto.UpdateGateStability:
		request.Path, request.ExpectedStatus, request.Samples = "/healthz", http.StatusOK, 2
		request.WindowMillis, request.IntervalMillis = 1, 1
	case hostdproto.UpdateGateRollback:
		request.PreviousVersion, request.Path, request.ExpectedStatus, request.Samples, request.TimeoutMillis = "2026.09.02.1", "/healthz", http.StatusOK, 2, 1000
	}
	return request
}

func TestStandaloneUpdateGateCompletesExactLifecycleAndReload(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "gate.json")
	health := http.NewServeMux()
	registerHostLivenessAndDiagnostics(health, nil, nil, nil, nil, nil)
	gate, err := newStandaloneUpdateGate(standaloneUpdateGateConfig{MachineID: "machine_01", StatePath: statePath, Health: health})
	if err != nil {
		t.Fatal(err)
	}
	targetResponse, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil || targetResponse.Target.Scope != hostdproto.UpdateGateScopeStandalone || targetResponse.Target.TunnelID != "" {
		t.Fatalf("target=%+v err=%v", targetResponse.Target, err)
	}
	target := targetResponse.Target
	for _, operation := range []string{hostdproto.UpdateGateCandidate, hostdproto.UpdateGateDrain, hostdproto.UpdateGateStability, hostdproto.UpdateGateCommit} {
		if _, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(operation, &target)); err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
	}
	reloaded, err := newStandaloneUpdateGate(standaloneUpdateGateConfig{MachineID: "machine_01", StatePath: statePath, Health: health})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateCommit, &target)); err != nil {
		t.Fatalf("committed replay: %v", err)
	}
	// Final metadata commit can succeed before helper cleanup. The same signed
	// transaction must still validate health after durable gate reload.
	request := standaloneGateRequest(hostdproto.UpdateGateStability, &target)
	if _, err := reloaded.HandleUpdateGate(context.Background(), request); err != nil {
		t.Fatalf("committed stability after reload: %v", err)
	}
	for _, mutate := range []func(*hostdproto.UpdateGateRequest){
		func(r *hostdproto.UpdateGateRequest) { r.Path = "/other" },
		func(r *hostdproto.UpdateGateRequest) { r.ExpectedStatus = http.StatusNoContent },
		func(r *hostdproto.UpdateGateRequest) { r.Samples++ },
		func(r *hostdproto.UpdateGateRequest) { r.ManifestSHA256 = strings.Repeat("b", 64) },
		func(r *hostdproto.UpdateGateRequest) { r.Version = "2026.09.02.3" },
		func(r *hostdproto.UpdateGateRequest) {
			target := *r.ExpectedTarget
			target.MachineID = "another_machine"
			r.ExpectedTarget = &target
		},
	} {
		wrong := request
		mutate(&wrong)
		if _, err := reloaded.HandleUpdateGate(context.Background(), wrong); err == nil {
			t.Fatal("committed revalidation accepted a different signed policy")
		}
	}
	reloaded.config.Health = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	if _, err := reloaded.HandleUpdateGate(context.Background(), request); err == nil {
		t.Fatal("committed recovery ignored failed health check")
	}

}

func TestStandaloneUpdateGateCompletesAfterRestartBetweenDrainAndCommit(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "gate.json")
	health := http.NewServeMux()
	registerHostLivenessAndDiagnostics(health, nil, nil, nil, nil, nil)
	config := standaloneUpdateGateConfig{MachineID: "machine_01", StatePath: statePath, Health: health}
	gate, err := newStandaloneUpdateGate(config)
	if err != nil {
		t.Fatal(err)
	}
	targetResponse, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil {
		t.Fatal(err)
	}
	target := targetResponse.Target
	for _, operation := range []string{hostdproto.UpdateGateCandidate, hostdproto.UpdateGateDrain} {
		if _, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(operation, &target)); err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
	}
	reloaded, err := newStandaloneUpdateGate(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{hostdproto.UpdateGateStability, hostdproto.UpdateGateCommit} {
		if _, err := reloaded.HandleUpdateGate(context.Background(), standaloneGateRequest(operation, &target)); err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
	}
}

func TestStandaloneUpdateGateRollsBackAnUndrainedUpdate(t *testing.T) {
	health := http.NewServeMux()
	registerHostLivenessAndDiagnostics(health, nil, nil, nil, nil, nil)
	gate, err := newStandaloneUpdateGate(standaloneUpdateGateConfig{
		MachineID: "machine_01",
		StatePath: filepath.Join(t.TempDir(), "gate.json"),
		Health:    health,
	})
	if err != nil {
		t.Fatal(err)
	}
	targetResponse, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil {
		t.Fatal(err)
	}
	target := targetResponse.Target
	if _, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateCandidate, &target)); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateRollback, &target)); err != nil {
		t.Fatalf("rollback before the drain: %v", err)
	}
	if !gate.transactions["transaction_01"].RolledBack {
		t.Fatal("rollback did not retain exact completion receipt")
	}
	gate, err = newStandaloneUpdateGate(gate.config)
	if err != nil {
		t.Fatal(err)
	}
	// The production deployment provider resolves CurrentTarget again before
	// replaying rollback; retaining a cached target would miss this boundary.
	replayedTarget, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil || replayedTarget.Target != target {
		t.Fatalf("resolve completed rollback target after restart: target=%+v err=%v", replayedTarget.Target, err)
	}
	for _, field := range []string{"manifest", "version"} {
		wrongTarget := standaloneGateRequest(hostdproto.UpdateGateTarget, nil)
		if field == "manifest" {
			wrongTarget.ManifestSHA256 = strings.Repeat("b", 64)
		} else {
			wrongTarget.Version = "2026.09.08.999"
		}
		if _, err := gate.HandleUpdateGate(context.Background(), wrongTarget); !errors.Is(err, errStandaloneUpdateGate) {
			t.Fatalf("wrong %s accepted for completed target lookup: %v", field, err)
		}
	}
	if _, err = gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateRollback, &target)); err != nil {
		t.Fatalf("rollback retry after restart: %v", err)
	}
	wrong := standaloneGateRequest(hostdproto.UpdateGateRollback, &target)
	wrong.ManifestSHA256 = strings.Repeat("b", 64)
	if _, err = gate.HandleUpdateGate(context.Background(), wrong); !errors.Is(err, errStandaloneUpdateGate) {
		t.Fatalf("wrong rollback receipt accepted: %v", err)
	}
}

func TestHostsAlwaysExposeUpdateGate(t *testing.T) {
	root := t.TempDir()
	runtimeConfig := runtimeconfig.Config{StateRoot: root, Version: "test", Limits: runtimeconfig.DefaultLimits, Resources: runtimeconfig.DefaultResources}
	host, err := NewHost(context.Background(), HostConfig{Runtime: runtimeConfig, ListenAddress: "127.0.0.1:0", WorkspaceRoot: root, MachineID: "machine_01", InboxPath: func() (string, error) { return root, nil }}, HostDependencies{
		SessionLauncherFactory: machineTestLauncherFactory, Authorizer: func(string) (server.Authorizer, error) { return hostAuthorizer{}, nil }, NetworkMonitor: machineServiceStub{}, RuntimeObservationService: machineServiceStub{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Shutdown(context.Background())
	if host.UpdateGate() == nil {
		t.Fatal("machine runtime omitted standalone update gate")
	}
}

func TestStandaloneUpdateGatePurgeUsesBoundedLedger(t *testing.T) {
	now := time.Now().UTC()
	health := http.NewServeMux()
	registerHostLivenessAndDiagnostics(health, nil, nil, nil, nil, nil)
	gate, err := newStandaloneUpdateGate(standaloneUpdateGateConfig{MachineID: "machine_01", StatePath: filepath.Join(t.TempDir(), "gate.json"), Health: health, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	response, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil {
		t.Fatal(err)
	}
	// Drained and then abandoned (its helper died): it must not stay in the bounded ledger for good.
	for _, operation := range []string{hostdproto.UpdateGateCandidate, hostdproto.UpdateGateDrain} {
		if _, err := gate.HandleUpdateGate(context.Background(), standaloneGateRequest(operation, &response.Target)); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(3 * time.Hour)
	gate.purge()
	if len(gate.transactions) != 0 {
		t.Fatal("expired standalone transaction retained")
	}
}

// pb update closed file transfers before the restart: a running send stood still for up to 10 s until the next worker
// served, or failed (2026-12-24). The running worker keeps its transfers and takes new ones until the next one does.
func TestAnUpdateLeavesFileTransfersOpen(t *testing.T) {
	// Only a hang guard, over the whole test: opening the store alone passed 5 s under -race on a Windows runner.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	root := t.TempDir()
	durable, err := store.Open(ctx, store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer durable.Close()
	transfers, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "transfers"), LocalMachineID: "machine_local", Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("chunk")
	sum := sha256.Sum256(data)
	created, err := transfers.Create(ctx, filetransfer.CreateRequest{BatchID: "fb_update", SourceMachineID: "machine_source", DestinationMachineID: "machine_local", InitiatingUserID: "user_1", Files: []filetransfer.File{{Basename: "chunk.bin", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}})
	if err != nil {
		t.Fatal(err)
	}
	health := http.NewServeMux()
	registerHostLivenessAndDiagnostics(health, nil, nil, nil, nil, nil)
	gate, err := newStandaloneUpdateGate(standaloneUpdateGateConfig{MachineID: "machine_01", StatePath: filepath.Join(root, "gate.json"), Health: health})
	if err != nil {
		t.Fatal(err)
	}
	response, err := gate.HandleUpdateGate(ctx, standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
	if err != nil {
		t.Fatal(err)
	}
	target := response.Target
	if _, err := gate.HandleUpdateGate(ctx, standaloneGateRequest(hostdproto.UpdateGateCandidate, &target)); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	appendDone := make(chan error, 1)
	go func() { _, err := transfers.Append(ctx, created[0].ID, 0, reader); appendDone <- err }()
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.HandleUpdateGate(ctx, standaloneGateRequest(hostdproto.UpdateGateDrain, &target)); err != nil {
		t.Fatalf("an open transfer held the update off: %v", err)
	}
	if transfers.ActiveCount() != 1 {
		t.Fatal("the update stopped a running transfer")
	}
	if _, err := transfers.Create(ctx, filetransfer.CreateRequest{BatchID: "fb_during", SourceMachineID: "machine_source", DestinationMachineID: "machine_local", InitiatingUserID: "user_1", Files: []filetransfer.File{{Basename: "another.bin", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}}); err != nil {
		t.Fatalf("a send during the update: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-appendDone; err != nil {
		t.Fatal(err)
	}
	if _, err := transfers.Complete(ctx, created[0].ID); err != nil {
		t.Fatalf("the transfer did not finish during the update: %v", err)
	}
}

// A stability observation holds the gate for its whole window; a release check's target lookup must answer at once,
// not queue (queued lookups kept hostd socket slots until the stability gate's next connection failed EPIPE).
func TestStandaloneUpdateGateTargetLookupDoesNotWaitBehindStability(t *testing.T) {
	health := http.NewServeMux()
	registerHostLivenessAndDiagnostics(health, nil, nil, nil, nil, nil)
	gate, err := newStandaloneUpdateGate(standaloneUpdateGateConfig{MachineID: "machine_01", StatePath: filepath.Join(t.TempDir(), "gate.json"), Health: health})
	if err != nil {
		t.Fatal(err)
	}
	gate.mu.Lock() // as the stability loop does
	defer gate.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		response, err := gate.HandleUpdateGate(ctx, standaloneGateRequest(hostdproto.UpdateGateTarget, nil))
		if err == nil && response.Target != gate.target() {
			err = errors.New("wrong target")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("target lookup waited behind the held gate")
	}
}
