//go:build darwin || linux || windows

package hostruntimecmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// Fakes for the hostd generation handover tests (worker_handover_unix_test.go, host_child_handover_windows_test.go).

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

// takeoverHostFactory is the next generation's host: it uses the address the running generation holds, as
// hostruntime.NewProductionOwner does.
func takeoverHostFactory() hostdHostFactory {
	return func(_ context.Context, _ string, environ func(string) string) (hostdHost, error) {
		return echoHost{environ(hostruntime.ListenAddressEnv)}, nil
	}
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
		if told := os.Getenv(hostruntime.ListenAddressEnv); told != listener.Addr().String() {
			return nil, fmt.Errorf("the worker is told address %q, hostd bound %s", told, listener.Addr())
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
