//go:build windows

package hostruntimecmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"

	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// L15: a Windows hostd generation records its random handover pipe and token for the next host child, which reads
// them back; a damaged record is refused (the next generation then starts fresh).
func TestWindowsHandoverRecord(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := readWindowsHandover(dir); err == nil {
		t.Fatal("no record: want an error")
	}
	pipe := testWindowsPipe(t) + ".handover"
	token, err := writeWindowsHandover(dir, pipe)
	if err != nil {
		t.Fatal(err)
	}
	gotPipe, gotToken, err := readWindowsHandover(dir)
	if err != nil || gotPipe != pipe || hex.EncodeToString(gotToken) != hex.EncodeToString(token) {
		t.Fatalf("read back %q %x %v; want %q %x", gotPipe, gotToken, err, pipe, token)
	}
	for _, damaged := range []string{"", pipe, pipe + "\nzz\n", `\\.\pipe\other` + "\n" + hex.EncodeToString(token) + "\n"} {
		if err := os.WriteFile(filepath.Join(dir, windowsHandoverFile), []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readWindowsHandover(dir); err == nil {
			t.Fatalf("damaged record %q accepted", damaged)
		}
	}
}

// A draining generation keeps draining while the record still names its own pipe (the successor has not recorded
// its own yet) or a pipe that is served, and stops once the successor's pipe is gone (paperboatd stopped it).
func TestWindowsDrainingGenerationWatchesItsSuccessor(t *testing.T) {
	defer func(poll time.Duration) { successorPoll = poll }(successorPoll)
	successorPoll = 20 * time.Millisecond
	dir := t.TempDir()
	own := testWindowsPipe(t) + ".handover"
	if _, err := writeWindowsHandover(dir, own); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gone := make(chan struct{})
	go watchWindowsSuccessor(ctx, dir, own, func() { close(gone) })
	select {
	case <-gone:
		t.Fatal("stopped while the record named this generation's own pipe")
	case <-time.After(200 * time.Millisecond):
	}
	successor := testWindowsPipe(t) + ".handover"
	listener, err := winio.ListenPipe(successor, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			_ = connection.Close()
		}
	}()
	if _, err := writeWindowsHandover(dir, successor); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gone:
		t.Fatal("stopped while the successor served")
	case <-time.After(300 * time.Millisecond):
	}
	_ = listener.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("kept draining after the successor's pipe was gone")
	}
}

func testWindowsPipe(t *testing.T) string {
	t.Helper()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	return `\\.\pipe\paperboat-hostd-test-` + hex.EncodeToString(suffix[:])
}

const windowsGenerationHelperEnv = "PAPERBOAT_TEST_HOSTD_OLD_GENERATION"

// L15 on Windows: a host child restarted for an update or reinstall takes over from the generation still serving,
// which runs in its own process (its own job, as after paperboatd restarts). As tmux, EternalTerminal and mosh keep
// the old server for its sessions, the old generation keeps every connection it accepted until it finishes and then
// exits; new connections reach the new generation. Unlike Unix (TestHostdUpdateKeepsConnectionsAndAcceptsThroughout)
// the loopback port itself cannot be shared between two accepting processes on Windows, so it moves: connections dialed
// in the milliseconds between are refused and retried by their clients, as across Tailscale's Windows service restart.
func TestWindowsHostdUpdateKeepsConnectionsAndServesNewOnes(t *testing.T) {
	t.Setenv(hostruntime.ListenAddressEnv, "") // hostd sets it
	root := windowsGenerationRoot(t)
	address := freeLoopbackAddress(t)
	exited := startOldWindowsGeneration(t, root, address)
	// The running worker's own record, next to hostd's state directory.
	recorded := filepath.Join(filepath.Dir(root), "runtime")
	if err := os.MkdirAll(recorded, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recorded, "worker-local.json"), []byte(`{"listen_address":"`+address+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	established := dialGeneration(t, address, "old")
	dialer := startGenerationDialer(address)
	waitDialer := func(owner string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); dialer.last() != owner; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the dialer never reached the %s generation: %v", owner, dialer.counts())
			}
		}
	}
	waitDialer("old")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHostdWith(ctx, io.Discard, windowsGenerationConfig(root, nil), takeoverHostFactory(), echoBindingWorkerFactory("new"))
	}()
	waitDialer("new")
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
	owners, _ := dialer.stop() // a dial during the port's move may be refused (see above)
	if !slices.Contains(owners, "old") || !slices.Contains(owners, "new") {
		t.Fatalf("owners %v: want both generations", dialer.counts())
	}
	// The new generation now serves its own handover pipe for the next update.
	if pipe, _, err := readWindowsHandover(root); err != nil || !strings.HasSuffix(pipe, ".handover") {
		t.Fatalf("handover record after the update: %q, %v", pipe, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the new generation did not stop")
	}
}

// startOldWindowsGeneration runs the old generation in its own process (TestWindowsHostdHandoverHelperOldGeneration)
// and returns once it serves; the channel reports its exit.
func startOldWindowsGeneration(t *testing.T, root, address string) <-chan error {
	t.Helper()
	old := exec.Command(os.Args[0], "-test.run=^TestWindowsHostdHandoverHelperOldGeneration$")
	old.Env = append(os.Environ(), windowsGenerationHelperEnv+"="+root, "PAPERBOAT_TEST_HOSTD_ADDRESS="+address)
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

// TestWindowsHostdHandoverHelperOldGeneration is the old generation's process for the test above. Its paperboatd is
// gone (Retire closed), so it serves only until the new generation takes over, then drains and returns.
func TestWindowsHostdHandoverHelperOldGeneration(t *testing.T) {
	root := os.Getenv(windowsGenerationHelperEnv)
	if root == "" {
		t.Skip("helper process")
	}
	retire := make(chan struct{})
	close(retire)
	address := os.Getenv("PAPERBOAT_TEST_HOSTD_ADDRESS")
	if err := runHostdWith(context.Background(), os.Stdout, windowsGenerationConfig(root, retire), echoHostFactory(address), echoBindingWorkerFactory("old")); err != nil {
		t.Fatal(err)
	}
}

// windowsGenerationRoot is hostd's state directory with the worker executable fixture it checks.
func windowsGenerationRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pb.exe"), []byte("test fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

// windowsGenerationConfig gives each generation its own random lifecycle pipe, as hostChildHostdSocket does.
func windowsGenerationConfig(root string, retire <-chan struct{}) HostChildHostd {
	var suffix [8]byte
	_, _ = rand.Read(suffix[:])
	socket := `\\.\pipe\paperboat-hostd-test-` + hex.EncodeToString(suffix[:])
	return HostChildHostd{Socket: socket, StateDir: root, Executable: filepath.Join(root, "pb.exe"), Token: bytes.Repeat([]byte{0x53}, 32), Retire: retire}
}

// echoBindingWorker is echoWorker speaking the Windows worker's handover lines: it binds the runtime address on
// "bind" (HTTPService.Bind, retrying a busy address for up to 2 s), closes it on "stop" and binds it again on "resume".
// The production worker reads each line by polling its control pipe every workerControlFastPoll; that wait is added.
type echoBindingWorker struct {
	*echoWorker
	address string
}

// It binds the address hostd puts in the worker's environment.
func echoBindingWorkerFactory(name string) hostdWorkerFactory {
	return func(context.Context, workerStartRequest) (workerProcess, error) {
		address := os.Getenv(hostruntime.ListenAddressEnv)
		return &echoBindingWorker{echoWorker: &echoWorker{name: name, conns: map[net.Conn]bool{}}, address: address}, nil
	}
}

func (w *echoBindingWorker) BindControlPlane(context.Context) error {
	retry := time.NewTicker(workerControlFastPoll)
	defer retry.Stop()
	for deadline := time.Now().Add(2 * time.Second); ; <-retry.C {
		listener, err := net.Listen("tcp", w.address)
		if err == nil {
			w.listener, w.served = listener, make(chan struct{})
			go w.serve()
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
	}
}

func (w *echoBindingWorker) StopAccepting(context.Context) error {
	_ = w.listener.Close()
	<-w.served
	return nil
}

func (w *echoBindingWorker) ResumeAccepting(ctx context.Context) error {
	return w.BindControlPlane(ctx)
}
