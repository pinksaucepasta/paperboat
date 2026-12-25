//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

// The e2e container (2026-12-10): hostd bound <socket>.workloads itself and then its bridge bound the same path, so
// the bridge found it "already served" and every host child start failed with "terminal owner unavailable" and
// restarted. The workloads socket is the bridge's alone.
func TestRunHostdServesTheWorkloadsBridgeOnItsSocket(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pbb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	hostdRoot := filepath.Join(root, "hostd")
	if err := os.Mkdir(hostdRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hostdRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(hostdRoot, "hostd.sock")
	if err := os.WriteFile(filepath.Join(root, "pb"), []byte("test fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := HostChildHostd{Socket: socket, StateDir: hostdRoot, Executable: filepath.Join(root, "pb"), Token: bytes.Repeat([]byte{0x54}, 32)}
	host := &runHostdBridgeHost{runHostdObservationHost: newRunHostdObservationHost(), bridgeDone: make(chan error, 1)}
	// The work socket gets the owner only with its capability bound (its gate calls carry it to the worker).
	published := make(chan bool, 1)
	config.Owner = func(HostChildWork) { published <- host.bridge != nil }
	worker := &runHostdObservationWorker{host: host.runHostdObservationHost}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runHostdWith(ctx, io.Discard, config,
			func(context.Context, string, func(string) string) (hostdHost, error) { return host, nil },
			func(context.Context, workerStartRequest) (workerProcess, error) { return worker, nil },
		)
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !host.activated.Load() {
		select {
		case <-host.notify:
		case err := <-done:
			t.Fatalf("hostd exited before its worker was active: %v", err)
		case <-deadline.C:
			t.Fatal("hostd did not activate its worker")
		}
	}
	select {
	case bound := <-published:
		if !bound {
			t.Fatal("hostd published its owner before binding its lifecycle capability")
		}
	default:
		t.Fatal("hostd did not publish its owner to the work socket")
	}
	connection, err := net.Dial("unix", HostdPrivateSocket(socket)+".workloads")
	if err != nil {
		t.Fatalf("the workloads bridge does not answer on its socket: %v", err)
	}
	_ = connection.Close()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errHostdStoppedServing) {
			t.Fatalf("stopped while serving = %v, want errHostdStoppedServing", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hostd did not shut down")
	}
	if err := <-host.bridgeDone; err != nil {
		t.Fatalf("the bridge ended with %v", err)
	}
}

// runHostdBridgeHost serves a real workloads bridge, as hostruntime.ProcessOwner does.
type runHostdBridgeHost struct {
	*runHostdObservationHost
	bridge     *workloadbridge.Server
	bridgeDone chan error
}

func (h *runHostdBridgeHost) BindLifecycle(endpoint string, token []byte, fence func() hostdproto.Status, acquire func(string, uint64) (func(), error)) {
	// The bridge only checks Sessions is set: this test never sends it a terminal request.
	h.bridge = &workloadbridge.Server{Endpoint: endpoint, Token: token, Sessions: struct{ session.Service }{}, SessionOnly: true, Fence: fence, AcquireActive: acquire, Ready: make(chan error, 1), MaximumConcurrent: 1}
}

func (h *runHostdBridgeHost) Whois(context.Context, string, netip.AddrPort) (appidentity.Visitor, error) {
	return appidentity.Visitor{}, nil
}

func (h *runHostdBridgeHost) FileTransfers(context.Context) (int, error) { return 0, nil }

func (h *runHostdBridgeHost) HandleUpdateGate(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error) {
	return hostdproto.UpdateGateResponse{}, nil
}

func (h *runHostdBridgeHost) StartBridge(ctx context.Context) error {
	go func() { h.bridgeDone <- h.bridge.Run(ctx) }()
	return <-h.bridge.Ready
}
