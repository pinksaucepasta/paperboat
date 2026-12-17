//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

func TestRuntimeWorkerEntryActivatesFencedHostdLease(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pbwrk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	token := bytes.Repeat([]byte{0x41}, 32)
	tokenPath := filepath.Join(root, "worker.token")
	if err := os.WriteFile(tokenPath, token, 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{
		SocketPath: filepath.Join(root, "socket", "hostd.sock"), StatePath: filepath.Join(root, "state", "fence.json"),
		UID: os.Geteuid(), GID: os.Getegid(), Token: token, APIMin: 1, APIMax: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	serverCtx, stopServer := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	// Bind before serving: the socket file appears at bind, before listen, so polling for it is not readiness.
	listener, err := server.Listen(filepath.Join(root, "socket", "hostd.sock"))
	if err != nil {
		t.Fatalf("hostd socket failed to start: %v", err)
	}
	go func() { serverDone <- server.Serve(serverCtx, listener) }()
	t.Cleanup(func() { stopServer(); <-serverDone })

	workerCtx, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()
	done := make(chan error, 1)
	output := newLockedBuffer()
	go func() {
		done <- runWorkerWith(workerCtx, []string{
			"--socket", filepath.Join(root, "socket", "hostd.sock"), "--token-file", tokenPath,
			"--worker-id", "runtime-test", "--version", "test", "--heartbeat", "1m",
		}, bytes.NewReader(nil), output, &bytes.Buffer{}, func(context.Context, string, []byte, string, uint64, string) (workerFeature, error) {
			return testWorkerFeature{}, nil
		})
	}()
	const expectedOutput = "ready 1 1\nactive 1 1\n"
	activationCtx, cancelActivation := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelActivation()
	for output.String() != expectedOutput {
		select {
		case err := <-done:
			t.Fatalf("worker exited before activation: status=%+v output=%q err=%v", server.Status(), output.String(), err)
		case <-output.changed:
		case <-activationCtx.Done():
			t.Fatalf("worker did not activate before deadline: status=%+v output=%q", server.Status(), output.String())
		}
	}
	if status := server.Status(); status.State != hostdproto.StateActive || status.LastHeartbeatUnixMilli == 0 {
		t.Fatalf("worker reported activation without active fence: status=%+v output=%q", status, output.String())
	}
	stopWorker()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if output.String() != expectedOutput {
		t.Fatalf("output=%q", output.String())
	}
}

// TestRunHostdKeepsStableObservationAliveAfterWorkerActivation protects the
// real hostd ownership boundary. The external worker is only a lifecycle
// candidate; activating or stopping it must not stop the stable host's
// presence loop. The production host factory is injected here only to keep
// the test deterministic and avoid starting a real control-plane client.
func TestRunHostdKeepsStableObservationAliveAfterWorkerActivation(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pbh-")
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
	if err := os.WriteFile(filepath.Join(root, "pb"), []byte("test fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	config := HostChildHostd{Socket: socket, StateDir: hostdRoot, Executable: filepath.Join(root, "pb"), Token: bytes.Repeat([]byte{0x53}, 32)}

	host := newRunHostdObservationHost()
	// The host child's "ready" (pb service restart's wait) comes from Ready: only once the worker is active.
	readyActive := make(chan bool, 1)
	config.Ready = func() { readyActive <- host.activated.Load() }
	worker := &runHostdObservationWorker{host: host}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHostdWith(ctx, io.Discard, config,
			func(context.Context, string, func(string) string) (hostdHost, error) {
				return host, nil
			},
			func(context.Context, workerStartRequest) (workerProcess, error) {
				return worker, nil
			},
		)
	}()

	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for host.postActivation.Load() < 2 {
		select {
		case <-host.notify:
		case err := <-done:
			t.Fatalf("runHostd exited before worker activation: %v", err)
		case <-deadline.C:
			t.Fatalf("post-activation observations=%d, want at least 2; total=%d", host.postActivation.Load(), host.calls.Load())
		}
	}
	select {
	case active := <-readyActive:
		if !active {
			t.Fatal("hostd reported ready before the worker was active")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hostd never reported ready")
	}
	cancel()
	select {
	case err := <-done:
		// A serving hostd that a signal stops must not exit 0: the service manager would keep it down.
		if !errors.Is(err, errHostdStoppedServing) {
			t.Fatalf("stopped while serving = %v, want errHostdStoppedServing", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runHostd did not shut down")
	}
	if !worker.stopped.Load() {
		t.Fatal("hostd did not stop the external worker")
	}
	if !host.stopped.Load() {
		t.Fatal("hostd did not shut down the stable host")
	}
}

type runHostdObservationHost struct {
	calls          atomic.Int64
	postActivation atomic.Int64
	activated      atomic.Bool
	started        atomic.Bool
	stopped        atomic.Bool
	notify         chan struct{}
	stop           chan struct{}
	stopOnce       sync.Once
	done           chan struct{}
}

func newRunHostdObservationHost() *runHostdObservationHost {
	return &runHostdObservationHost{notify: make(chan struct{}, 16), stop: make(chan struct{}), done: make(chan struct{})}
}

func (h *runHostdObservationHost) StartHostd(context.Context) error {
	if !h.started.CompareAndSwap(false, true) {
		return nil
	}
	h.observe()
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		defer close(h.done)
		for {
			select {
			case <-ticker.C:
				h.observe()
			case <-h.stop:
				return
			}
		}
	}()
	return nil
}

func (h *runHostdObservationHost) ShutdownHostd(context.Context) error {
	h.stopOnce.Do(func() { close(h.stop) })
	if h.started.Load() {
		<-h.done
	}
	h.stopped.Store(true)
	return nil
}

func (h *runHostdObservationHost) OpenSSHStreams(context.Context) (int, error) { return 0, nil }

func (h *runHostdObservationHost) WorkloadStatus() hostdproto.WorkloadStatus {
	return hostdproto.WorkloadStatus{}
}

func (*runHostdObservationHost) UpdateGate() hostdproto.UpdateGateHandler { return nil }

func (h *runHostdObservationHost) activate() {
	h.activated.Store(true)
}

func (h *runHostdObservationHost) observe() {
	h.calls.Add(1)
	if h.activated.Load() {
		h.postActivation.Add(1)
	}
	select {
	case h.notify <- struct{}{}:
	default:
	}
}

type runHostdObservationWorker struct {
	host    *runHostdObservationHost
	stopped atomic.Bool
}

func (w *runHostdObservationWorker) Ready(context.Context) (hostdproto.Status, error) {
	return hostdproto.Status{State: hostdproto.StateCandidate, WorkerID: "runtime-test", APIVersion: 1, Epoch: 1}, nil
}

func (w *runHostdObservationWorker) Activate(context.Context) (hostdproto.Status, error) {
	w.host.activate()
	return hostdproto.Status{State: hostdproto.StateActive, WorkerID: "runtime-test", APIVersion: 1, Epoch: 1}, nil
}

func (w *runHostdObservationWorker) Stop(context.Context) error {
	w.stopped.Store(true)
	return nil
}

type lockedBuffer struct {
	mu      sync.Mutex
	b       bytes.Buffer
	changed chan struct{}
}

func newLockedBuffer() *lockedBuffer {
	return &lockedBuffer{changed: make(chan struct{}, 1)}
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.b.Write(p)
	b.mu.Unlock()
	if n > 0 {
		select {
		case b.changed <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type testWorkerFeature struct{}

func (testWorkerFeature) Health(context.Context) error   { return nil }
func (testWorkerFeature) Shutdown(context.Context) error { return nil }

func workerStartupFixture(t *testing.T) (*hostdproto.Server, string, []byte, []string) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "pb-startup-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	endpoint := filepath.Join(root, "hostd.sock")
	token := bytes.Repeat([]byte{0x56}, 32)
	tokenPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokenPath, token, 0600); err != nil {
		t.Fatal(err)
	}
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: endpoint, StatePath: filepath.Join(root, "state", "fence.json"), UID: os.Geteuid(), GID: os.Getegid(), Token: token, APIMin: 1, APIMax: 1})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := server.Listen(endpoint) // bound and listening on return: callers need no readiness wait
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("listener cleanup: %v", err)
		}
	})
	return server, endpoint, token, []string{"--socket", endpoint, "--token-file", tokenPath}
}

// TestWorkerLivenessReportsAFrozenWorker: test-l2 (2026-11-13) kept a worker
// alive that had stopped serving and heartbeating; hostd never restarted it and
// the machine showed offline for 2.5 h. A heartbeat that stops advancing for
// workerFrozenAfter of hostd's own time is now a lost worker.
func TestWorkerLivenessReportsAFrozenWorker(t *testing.T) {
	start := time.Now()
	active := func(epoch uint64, beat int64) hostdproto.Status {
		return hostdproto.Status{State: hostdproto.StateActive, WorkerID: "runtime-test", Epoch: epoch, LastHeartbeatUnixMilli: beat}
	}
	var l workerLiveness
	if l.silent(active(1, 100), start) {
		t.Fatal("first observation reported silent")
	}
	// Heartbeats advancing every tick keep the worker alive however long it runs.
	for i := int64(1); i <= 10; i++ {
		if l.silent(active(1, 100+i), start.Add(time.Duration(i)*5*time.Second)) {
			t.Fatalf("advancing heartbeat reported silent at tick %d", i)
		}
	}
	base := start.Add(50 * time.Second)
	if l.silent(active(1, 110), base.Add(workerFrozenAfter)) {
		t.Fatal("silent at exactly the limit")
	}
	if !l.silent(active(1, 110), base.Add(workerFrozenAfter+time.Second)) {
		t.Fatal("frozen heartbeat was not reported")
	}
	// The checker itself did not run for longer than the deadline: the whole process was frozen, not the worker.
	base = base.Add(workerFrozenAfter + time.Second)
	frozen := base.Add(workerFrozenAfter + 30*time.Second)
	if l.silent(active(1, 110), frozen) {
		t.Fatal("a whole-process freeze was reported as a hung worker")
	}
	// Once ticks run again a worker that is really stuck is still reported.
	for i := time.Duration(5); i <= 120; i += 5 {
		if l.silent(active(1, 110), frozen.Add(i*time.Second)) {
			t.Fatalf("reported before the deadline at +%ds", i)
		}
	}
	if !l.silent(active(1, 110), frozen.Add(workerFrozenAfter+5*time.Second)) {
		t.Fatal("a stuck worker with ticking checker was not reported after the freeze")
	}
	// A new worker epoch (replacement) starts its own window.
	if l.silent(active(2, 110), frozen.Add(workerFrozenAfter+10*time.Second)) {
		t.Fatal("a new epoch inherited the old window")
	}
	// No active worker (candidate/empty) is never reported.
	var idle workerLiveness
	for i := 0; i < 10; i++ {
		if idle.silent(hostdproto.Status{State: hostdproto.StateCandidate}, start.Add(time.Duration(i)*workerFrozenAfter)) {
			t.Fatal("non-active worker reported silent")
		}
	}
}
