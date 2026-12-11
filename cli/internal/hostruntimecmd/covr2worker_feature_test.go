//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

var (
	covR2WorkerErrBind     = errors.New("cov bind owner gate failure")
	covR2WorkerErrStart    = errors.New("cov start feature failure")
	covR2WorkerErrShutdown = errors.New("cov shutdown feature failure")
	covR2WorkerErrFactory  = errors.New("cov production feature host failure")
)

type covR2WorkerFakeHost struct {
	bindErr     error
	startErr    error
	shutdownErr error
	state       hostruntime.State
	order       []string
	bindToken   []byte
}

func (h *covR2WorkerFakeHost) BindOwnerUpdateGate(token []byte) error {
	h.order = append(h.order, "bind")
	h.bindToken = append([]byte(nil), token...)
	return h.bindErr
}
func (h *covR2WorkerFakeHost) DeferControlPlaneBind() { h.order = append(h.order, "defer") }
func (h *covR2WorkerFakeHost) Start(context.Context) error {
	h.order = append(h.order, "start")
	return h.startErr
}
func (h *covR2WorkerFakeHost) State() hostruntime.State {
	h.order = append(h.order, "state")
	return h.state
}
func (h *covR2WorkerFakeHost) Shutdown(context.Context) error {
	h.order = append(h.order, "shutdown")
	return h.shutdownErr
}
func (h *covR2WorkerFakeHost) DrainLocal(context.Context) error {
	h.order = append(h.order, "drain")
	return nil
}
func (h *covR2WorkerFakeHost) StopAccepting() { h.order = append(h.order, "stop-accepting") }
func (h *covR2WorkerFakeHost) BindControlPlane(context.Context) error {
	h.order = append(h.order, "bind-control")
	return nil
}
func (h *covR2WorkerFakeHost) ResumeAccepting(context.Context) error {
	h.order = append(h.order, "resume")
	return nil
}

type covR2WorkerFactoryCapture struct {
	calls         int
	version       string
	hasSessions   bool
	hasExecutions bool
	dispatchNil   bool
	reconcileNil  bool
	carrierNil    bool
	epoch         uint64
	environNil    bool
}

func covR2WorkerInstallFeatureHostFactory(t *testing.T, host featureHost, factoryErr error) *covR2WorkerFactoryCapture {
	t.Helper()
	capture := &covR2WorkerFactoryCapture{}
	previous := newProductionFeatureHost
	newProductionFeatureHost = func(_ context.Context, version string, environ func(string) string, sessions session.Service, executions execprocess.Service, dispatch *server.NativeDispatchConfig, reconcileSSH func(context.Context, bool) error, workerEpoch uint64, carrierEvents func(context.Context, bool, bool) error) (featureHost, error) {
		capture.calls++
		capture.version = version
		capture.hasSessions = sessions != nil
		capture.hasExecutions = executions != nil
		capture.dispatchNil = dispatch == nil
		capture.reconcileNil = reconcileSSH == nil
		capture.carrierNil = carrierEvents == nil
		capture.epoch = workerEpoch
		capture.environNil = environ == nil
		if factoryErr != nil {
			return nil, factoryErr
		}
		return host, nil
	}
	t.Cleanup(func() { newProductionFeatureHost = previous })
	return capture
}

type covR2WorkerBridgeServer struct {
	socket      string
	healthCalls atomic.Int64
	closedConns atomic.Int64
}

func covR2WorkerStartBridge(t *testing.T) *covR2WorkerBridgeServer {
	t.Helper()
	root := shorttemp.Dir(t)
	bridge := &covR2WorkerBridgeServer{socket: filepath.Join(root, "hostd.sock")}
	listener, err := hostdproto.ListenWorkloads(bridge.socket + ".workloads")
	if err != nil {
		t.Fatalf("listen workloads: %v", err)
	}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			bridge.healthCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Data":{}}`)
		}),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				bridge.closedConns.Add(1)
			}
		},
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		<-done
		_ = hostdproto.RemoveWorkloadSocket(bridge.socket + ".workloads")
	})
	return bridge
}

func covR2WorkerWaitBridgeClosed(t *testing.T, bridge *covR2WorkerBridgeServer) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for bridge.closedConns.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("bridge idle connection was not closed after the failure")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func covR2WorkerAssertHostOrder(t *testing.T, host *covR2WorkerFakeHost, want ...string) {
	t.Helper()
	if !slices.Equal(host.order, want) {
		t.Fatalf("feature host calls = %v, want %v", host.order, want)
	}
}

func covR2WorkerFeatureContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func TestCovR2WorkerNewWorkerFeatureRefusesBadClientInputs(t *testing.T) {
	endpoint := filepath.Join(shorttemp.Dir(t), "hostd.sock")
	token32 := bytes.Repeat([]byte{0x43}, 32)
	for _, tc := range []struct {
		name   string
		token  []byte
		worker string
		epoch  uint64
	}{
		{"empty token", nil, "worker-one", 1},
		{"short token", bytes.Repeat([]byte{0x43}, 31), "worker-one", 1},
		{"long token", bytes.Repeat([]byte{0x43}, 33), "worker-one", 1},
		{"empty worker", token32, "", 1},
		{"zero epoch", token32, "worker-one", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := covR2WorkerFeatureContext(t)
			defer cancel()
			feature, err := newWorkerFeature(ctx, endpoint, tc.token, tc.worker, tc.epoch, "test-version")
			if feature != nil {
				t.Fatalf("feature = %v, want nil", feature)
			}
			if !errors.Is(err, session.ErrInvalidSession) {
				t.Fatalf("err = %v, want session.ErrInvalidSession", err)
			}
		})
	}
}

func TestCovR2WorkerNewWorkerFeatureRefusesMissingBridge(t *testing.T) {
	host := &covR2WorkerFakeHost{state: hostruntime.Running}
	capture := covR2WorkerInstallFeatureHostFactory(t, host, nil)
	socket := filepath.Join(shorttemp.Dir(t), "hostd.sock")
	ctx, cancel := covR2WorkerFeatureContext(t)
	defer cancel()
	feature, err := newWorkerFeature(ctx, socket, bytes.Repeat([]byte{0x43}, 32), "worker-one", 1, "test-version")
	if feature != nil {
		t.Fatalf("feature = %v, want nil", feature)
	}
	if !errors.Is(err, session.ErrOwnerUnavailable) {
		t.Fatalf("err = %v, want session.ErrOwnerUnavailable", err)
	}
	if errors.Is(err, session.ErrInvalidSession) {
		t.Fatalf("err = %v, want a transport failure, not ErrInvalidSession", err)
	}
	if capture.calls != 0 {
		t.Fatalf("production feature host factory called %d times after failed bridge health, want 0", capture.calls)
	}
	covR2WorkerAssertHostOrder(t, host)
}

func TestCovR2WorkerNewWorkerFeatureBindFailureRollsBack(t *testing.T) {
	bridge := covR2WorkerStartBridge(t)
	host := &covR2WorkerFakeHost{bindErr: covR2WorkerErrBind, shutdownErr: covR2WorkerErrShutdown, state: hostruntime.Running}
	capture := covR2WorkerInstallFeatureHostFactory(t, host, nil)
	token := bytes.Repeat([]byte{0x43}, 32)
	ctx, cancel := covR2WorkerFeatureContext(t)
	defer cancel()
	feature, err := newWorkerFeature(ctx, bridge.socket, token, "worker-one", 7, "test-version")
	if feature != nil {
		t.Fatalf("feature = %v, want nil", feature)
	}
	if !errors.Is(err, covR2WorkerErrBind) {
		t.Fatalf("err = %v, want the bind failure", err)
	}
	if !errors.Is(err, covR2WorkerErrShutdown) {
		t.Fatalf("err = %v, want the rollback shutdown failure joined in", err)
	}
	covR2WorkerAssertHostOrder(t, host, "bind", "shutdown")
	if !bytes.Equal(host.bindToken, token) {
		t.Fatalf("bind token = %q, want the worker capability token", host.bindToken)
	}
	if capture.calls != 1 || !capture.hasSessions || !capture.hasExecutions || !capture.dispatchNil || !capture.reconcileNil || !capture.carrierNil || capture.environNil || capture.epoch != 7 || capture.version != "test-version" {
		t.Fatalf("factory capture = %+v, want one call with bridge sessions/executions, epoch 7 and the worker version", capture)
	}
	if bridge.healthCalls.Load() == 0 {
		t.Fatal("bridge health was never probed")
	}
	covR2WorkerWaitBridgeClosed(t, bridge)
}

func TestCovR2WorkerNewWorkerFeatureStartFailureRollsBack(t *testing.T) {
	bridge := covR2WorkerStartBridge(t)
	host := &covR2WorkerFakeHost{startErr: covR2WorkerErrStart, shutdownErr: covR2WorkerErrShutdown, state: hostruntime.Running}
	covR2WorkerInstallFeatureHostFactory(t, host, nil)
	ctx, cancel := covR2WorkerFeatureContext(t)
	defer cancel()
	feature, err := newWorkerFeature(ctx, bridge.socket, bytes.Repeat([]byte{0x43}, 32), "worker-one", 1, "test-version")
	if feature != nil {
		t.Fatalf("feature = %v, want nil", feature)
	}
	if !errors.Is(err, covR2WorkerErrStart) {
		t.Fatalf("err = %v, want the start failure", err)
	}
	if !errors.Is(err, covR2WorkerErrShutdown) {
		t.Fatalf("err = %v, want the rollback shutdown failure joined in", err)
	}
	covR2WorkerAssertHostOrder(t, host, "bind", "start", "shutdown")
	covR2WorkerWaitBridgeClosed(t, bridge)
}

func TestCovR2WorkerNewWorkerFeatureNotRunningRollsBack(t *testing.T) {
	bridge := covR2WorkerStartBridge(t)
	host := &covR2WorkerFakeHost{shutdownErr: covR2WorkerErrShutdown, state: hostruntime.New}
	covR2WorkerInstallFeatureHostFactory(t, host, nil)
	ctx, cancel := covR2WorkerFeatureContext(t)
	defer cancel()
	feature, err := newWorkerFeature(ctx, bridge.socket, bytes.Repeat([]byte{0x43}, 32), "worker-one", 1, "test-version")
	if feature != nil {
		t.Fatalf("feature = %v, want nil", feature)
	}
	if !errors.Is(err, hostruntime.ErrHostInvalid) {
		t.Fatalf("err = %v, want hostruntime.ErrHostInvalid", err)
	}
	if !errors.Is(err, covR2WorkerErrShutdown) {
		t.Fatalf("err = %v, want the rollback shutdown failure joined in", err)
	}
	if err.Error() != "runtime feature did not become ready" {
		t.Fatalf("err message = %q, want the not-ready refusal", err.Error())
	}
	covR2WorkerAssertHostOrder(t, host, "bind", "start", "state", "shutdown")
	covR2WorkerWaitBridgeClosed(t, bridge)
}

func TestCovR2WorkerNewWorkerFeatureHostFactoryFailureClosesBridge(t *testing.T) {
	bridge := covR2WorkerStartBridge(t)
	host := &covR2WorkerFakeHost{state: hostruntime.Running}
	capture := covR2WorkerInstallFeatureHostFactory(t, host, covR2WorkerErrFactory)
	ctx, cancel := covR2WorkerFeatureContext(t)
	defer cancel()
	feature, err := newWorkerFeature(ctx, bridge.socket, bytes.Repeat([]byte{0x43}, 32), "worker-one", 1, "test-version")
	if feature != nil {
		t.Fatalf("feature = %v, want nil", feature)
	}
	if !errors.Is(err, covR2WorkerErrFactory) {
		t.Fatalf("err = %v, want the production host factory failure", err)
	}
	if capture.calls != 1 {
		t.Fatalf("factory calls = %d, want 1", capture.calls)
	}
	covR2WorkerAssertHostOrder(t, host)
	covR2WorkerWaitBridgeClosed(t, bridge)
}

func TestCovR2WorkerNewWorkerFeatureSuccessDefersBindAndKeepsBridge(t *testing.T) {
	bridge := covR2WorkerStartBridge(t)
	host := &covR2WorkerFakeHost{state: hostruntime.Running}
	covR2WorkerInstallFeatureHostFactory(t, host, nil)
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), deferControlPlaneBindKey{}, true), 10*time.Second)
	defer cancel()
	feature, err := newWorkerFeature(ctx, bridge.socket, bytes.Repeat([]byte{0x43}, 32), "worker-one", 1, "test-version")
	if err != nil {
		t.Fatalf("newWorkerFeature: %v", err)
	}
	if feature == nil {
		t.Fatal("feature = nil, want the active feature")
	}
	covR2WorkerAssertHostOrder(t, host, "bind", "defer", "start", "state")
	healthBefore := bridge.healthCalls.Load()
	if err := feature.Health(ctx); err != nil {
		t.Fatalf("feature health through the bridge: %v", err)
	}
	if bridge.healthCalls.Load() <= healthBefore {
		t.Fatalf("bridge health calls = %d, want more than %d after feature.Health", bridge.healthCalls.Load(), healthBefore)
	}
	time.Sleep(50 * time.Millisecond)
	if closed := bridge.closedConns.Load(); closed != 0 {
		t.Fatalf("bridge connections closed = %d after successful construction, want 0", closed)
	}
	if err := feature.Shutdown(ctx); err != nil {
		t.Fatalf("feature shutdown: %v", err)
	}
	covR2WorkerAssertHostOrder(t, host, "bind", "defer", "start", "state", "shutdown")
	covR2WorkerWaitBridgeClosed(t, bridge)
}
