//go:build darwin || linux

package hostruntimecmd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

const hostdGenerationHelperEnv = "PAPERBOAT_TEST_HOSTD_OLD_GENERATION"

// L15 (update drops SSH terminals, cuts streams, refuses connections for up to 10 s): a host child restarted for an
// update or reinstall must take the runtime listener over from the generation still serving. The old generation runs
// in its own process, as after paperboatd restarts: a connection it accepted before the handover keeps working until
// it finishes, every connection dialed throughout is accepted, and the old generation exits once its last connection
// is done. Before the fix the new generation could not bind the busy runtime address at all.
func TestHostdUpdateKeepsConnectionsAndAcceptsThroughout(t *testing.T) {
	root := hostdGenerationRoot(t)
	address := freeLoopbackAddress(t)
	exited := startOldGeneration(t, root, address)

	established := dialGeneration(t, address, "old")
	dialer := startGenerationDialer(address)
	// "Accepted throughout" needs the dialer on the old generation before the handover starts.
	for deadline := time.Now().Add(5 * time.Second); dialer.last() != "old"; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the dialer never reached the old generation: %v", dialer.counts())
		}
	}

	output := newLockedBuffer()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHostdWith(ctx, output, hostdGenerationConfig(root, nil), echoHostFactory(address), echoWorkerFactory("new"))
	}()
	for deadline := time.Now().Add(10 * time.Second); dialer.last() != "new"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the new generation never served; output %q, owners %v", output.String(), dialer.counts())
		}
	}
	// The old generation drains: its established connection still works after the commit.
	if _, err := established.Write([]byte("ping\n")); err != nil {
		t.Fatalf("established connection broke at the handover: %v", err)
	}
	if reply, err := bufio.NewReader(established).ReadString('\n'); err != nil || reply != "ping\n" {
		t.Fatalf("established connection reply = %q, %v", reply, err)
	}
	select {
	case err := <-exited:
		t.Fatalf("the old generation exited with a connection still open: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = established.Close()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("old generation after draining: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the old generation did not exit after its last connection finished")
	}
	owners, failures := dialer.stop()
	if len(failures) != 0 {
		t.Fatalf("%d connection(s) failed during the update, first: %v", len(failures), failures[0])
	}
	if !slices.Contains(owners, "old") || !slices.Contains(owners, "new") {
		t.Fatalf("owners %v: want both generations", dialer.counts())
	}
	// The new generation now serves the handover socket for the next update.
	if info, err := os.Lstat(hostdproto.HandoverPath(filepath.Join(root, "hostd.sock"))); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("handover socket after the update: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the new generation did not stop")
	}
}

// startOldGeneration runs the old generation in its own process (TestHostdHandoverHelperOldGeneration) and returns
// once it serves; the channel reports its exit.
func startOldGeneration(t *testing.T, root, address string) <-chan error {
	t.Helper()
	old := exec.Command(os.Args[0], "-test.run=^TestHostdHandoverHelperOldGeneration$")
	old.Env = append(os.Environ(), hostdGenerationHelperEnv+"="+root, "PAPERBOAT_TEST_HOSTD_ADDRESS="+address)
	old.Stderr = os.Stderr
	stdout, err := old.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Process.Kill() })
	lines := bufio.NewScanner(stdout)
	for lines.Scan() && !strings.Contains(lines.Text(), "pb daemon hostd ready") {
	}
	exited := make(chan error, 1)
	go func() {
		for lines.Scan() {
		}
		exited <- old.Wait()
	}()
	return exited
}

// A draining generation is invisible to the restarted paperboatd. When paperboatd stops the generation that took over
// (offline, set-user, reset, uninstall), the draining one must stop too instead of serving and holding files for
// the rest of its drain.
func TestHostdDrainingGenerationStopsWithItsSuccessor(t *testing.T) {
	root := hostdGenerationRoot(t)
	address := freeLoopbackAddress(t)
	exited := startOldGeneration(t, root, address)
	established := dialGeneration(t, address, "old")
	defer established.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHostdWith(ctx, io.Discard, hostdGenerationConfig(root, nil), echoHostFactory(address), echoWorkerFactory("new"))
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if owner, err := greet(address); err == nil && owner == "new" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the new generation never served")
		}
	}
	cancel() // paperboatd stops the current host child
	<-done
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the draining generation kept running after the generation that took over stopped")
	}
}

// TestHostdHandoverHelperOldGeneration is the old generation's process for the test above. Its paperboatd is gone
// (Retire closed), so it serves only until the new generation takes over, then drains and returns.
func TestHostdHandoverHelperOldGeneration(t *testing.T) {
	root := os.Getenv(hostdGenerationHelperEnv)
	if root == "" {
		t.Skip("helper process")
	}
	retire := make(chan struct{})
	close(retire)
	address := os.Getenv("PAPERBOAT_TEST_HOSTD_ADDRESS")
	if err := runHostdWith(context.Background(), os.Stdout, hostdGenerationConfig(root, retire), echoHostFactory(address), echoWorkerFactory("old")); err != nil {
		t.Fatal(err)
	}
}

// Without a successor, a generation whose paperboatd is gone stops after its bound instead of serving unsupervised.
func TestHostdRetiringWithoutSuccessorStops(t *testing.T) {
	root := hostdGenerationRoot(t)
	retire := make(chan struct{})
	close(retire)
	defer func(limit time.Duration) { hostdTakeoverLimit = limit }(hostdTakeoverLimit)
	hostdTakeoverLimit = 50 * time.Millisecond
	err := runHostdWith(context.Background(), io.Discard, hostdGenerationConfig(root, retire), echoHostFactory(freeLoopbackAddress(t)), echoWorkerFactory("old"))
	if !errors.Is(err, errHostdStoppedServing) {
		t.Fatalf("err = %v, want errHostdStoppedServing", err)
	}
}

func hostdGenerationRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "pbhg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.WriteFile(filepath.Join(root, "pb"), []byte("test fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func hostdGenerationConfig(root string, retire <-chan struct{}) HostChildHostd {
	return HostChildHostd{Socket: filepath.Join(root, "hostd.sock"), StateDir: root, Executable: filepath.Join(root, "pb"), Token: bytes.Repeat([]byte{0x53}, 32), Retire: retire}
}

func freeLoopbackAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func dialGeneration(t *testing.T, address, want string) net.Conn {
	t.Helper()
	connection, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	greeting, err := bufio.NewReader(connection).ReadString('\n')
	if err != nil || strings.TrimSpace(greeting) != want {
		t.Fatalf("greeting = %q, %v; want %s", greeting, err, want)
	}
	return connection
}

// generationDialer dials a fresh connection every few milliseconds and records which generation greeted it.
type generationDialer struct {
	mu       sync.Mutex
	seen     []string
	failures []error
	quit     chan struct{}
	done     chan struct{}
}

func startGenerationDialer(address string) *generationDialer {
	d := &generationDialer{quit: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(d.done)
		for {
			select {
			case <-d.quit:
				return
			case <-time.After(2 * time.Millisecond):
			}
			owner, err := greet(address)
			d.mu.Lock()
			if err != nil {
				d.failures = append(d.failures, err)
			} else {
				d.seen = append(d.seen, owner)
			}
			d.mu.Unlock()
		}
	}()
	return d
}

func greet(address string) (string, error) {
	connection, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		return "", err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	greeting, err := bufio.NewReader(connection).ReadString('\n')
	return strings.TrimSpace(greeting), err
}

func (d *generationDialer) last() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.seen) == 0 {
		return ""
	}
	return d.seen[len(d.seen)-1]
}

func (d *generationDialer) counts() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	counts := map[string]int{"failed": len(d.failures)}
	for _, owner := range d.seen {
		counts[owner]++
	}
	return counts
}

func (d *generationDialer) stop() ([]string, []error) {
	close(d.quit)
	<-d.done
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seen, d.failures
}

// echoHost is a hostd host with a runtime address and nothing else.
type echoHost struct{ address string }

func echoHostFactory(address string) hostdHostFactory {
	return func(context.Context, string, func(string) string) (hostdHost, error) { return echoHost{address}, nil }
}

func (echoHost) StartHostd(context.Context) error            { return nil }
func (echoHost) ShutdownHostd(context.Context) error         { return nil }
func (echoHost) WorkloadStatus() hostdproto.WorkloadStatus   { return hostdproto.WorkloadStatus{} }
func (echoHost) UpdateGate() hostdproto.UpdateGateHandler    { return nil }
func (echoHost) OpenSSHStreams(context.Context) (int, error) { return 0, nil }
func (h echoHost) RuntimeAddress() string                    { return h.address }

// echoWorker serves the inherited runtime listener like a worker: it greets each connection with its generation's
// name, echoes lines, and on Drain stops accepting and waits for its connections to finish.
type echoWorker struct {
	name     string
	listener net.Listener
	open     sync.WaitGroup
	served   chan struct{}
	mu       sync.Mutex
	conns    map[net.Conn]bool
}

func echoWorkerFactory(name string) hostdWorkerFactory {
	return func(_ context.Context, request workerStartRequest) (workerProcess, error) {
		listener, err := net.FileListener(request.Listener)
		if err != nil {
			return nil, err
		}
		w := &echoWorker{name: name, listener: listener, conns: map[net.Conn]bool{}, served: make(chan struct{})}
		go w.serve()
		return w, nil
	}
}

func (w *echoWorker) serve() {
	defer close(w.served)
	for {
		connection, err := w.listener.Accept()
		if err != nil {
			return
		}
		w.mu.Lock()
		w.conns[connection] = true
		w.open.Add(1)
		w.mu.Unlock()
		go func() {
			defer w.open.Done()
			defer connection.Close()
			if _, err := io.WriteString(connection, w.name+"\n"); err != nil {
				return
			}
			_, _ = io.Copy(connection, connection)
		}()
	}
}

func (w *echoWorker) Ready(context.Context) (hostdproto.Status, error) {
	return hostdproto.Status{State: hostdproto.StateCandidate, WorkerID: "runtime-test", APIVersion: 1, Epoch: 1}, nil
}

func (w *echoWorker) Activate(context.Context) (hostdproto.Status, error) {
	return hostdproto.Status{State: hostdproto.StateActive, WorkerID: "runtime-test", APIVersion: 1, Epoch: 1}, nil
}

func (w *echoWorker) Drain(ctx context.Context) error {
	_ = w.listener.Close()
	<-w.served // no Add after this, so Wait is safe
	finished := make(chan struct{})
	go func() { w.open.Wait(); close(finished) }()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return w.Stop(ctx)
	}
}

func (w *echoWorker) Stop(context.Context) error {
	_ = w.listener.Close()
	w.mu.Lock()
	for connection := range w.conns {
		_ = connection.Close()
	}
	w.mu.Unlock()
	return nil
}
