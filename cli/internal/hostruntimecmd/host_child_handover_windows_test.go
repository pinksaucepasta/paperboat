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

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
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

// L15 on Windows, as TestHostdUpdateKeepsConnectionsAndAcceptsThroughout on Unix: a host child restarted for an update
// or reinstall takes the runtime listener over from the generation still serving, which runs in its own process (its
// own job, as after paperboatd restarts). A connection it accepted before the handover keeps working until it
// finishes, every connection dialed throughout is accepted at once, and the old generation exits after its last
// connection. Before, the old worker closed the address and the new one bound it again: connections dialed in between
// were refused and one waiting in the old listener's queue was reset (5 to 8 refused per update with the worker's
// 20 ms control-pipe poll, every run).
func TestWindowsHostdUpdateKeepsConnectionsAndAcceptsThroughout(t *testing.T) {
	root := windowsGenerationRoot(t)
	address := freeLoopbackAddress(t)
	exited := startOldWindowsGeneration(t, root, address)

	established := dialGeneration(t, address, "old")
	// Several dialers, so the dials cover the moment the old generation stops accepting.
	dialers := make([]*generationDialer, 4)
	for i := range dialers {
		dialers[i] = startGenerationDialer(address)
	}
	waitDialers := func(owner string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			reached := true
			for _, dialer := range dialers {
				reached = reached && dialer.last() == owner
			}
			if reached {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the dialers never reached the %s generation: %v", owner, dialers[0].counts())
			}
		}
	}
	// "Accepted throughout" needs the dialers on the old generation before the handover starts.
	waitDialers("old")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runHostdWith(ctx, io.Discard, windowsGenerationConfig(root, nil), echoHostFactory(address), echoSharedWorkerFactory("new"))
	}()
	waitDialers("new")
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
	var owners []string
	for _, dialer := range dialers {
		seen, failures := dialer.stop()
		if len(failures) != 0 {
			t.Fatalf("%d connection(s) failed during the update, first: %v", len(failures), failures[0])
		}
		if slowest := dialer.slowestDial(); slowest > windowsHandoverSlowDial {
			t.Fatalf("a connection took %s during the update: refused and retried", slowest)
		}
		owners = append(owners, seen...)
	}
	if !slices.Contains(owners, "old") || !slices.Contains(owners, "new") {
		t.Fatalf("owners %v: want both generations", dialers[0].counts())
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

// windowsHandoverSlowDial: a loopback connect takes milliseconds, one waiting in the queue while acceptance moves a
// little longer; a refused connect Windows retries takes 500 ms or more.
const windowsHandoverSlowDial = 400 * time.Millisecond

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
	if err := runHostdWith(context.Background(), os.Stdout, windowsGenerationConfig(root, retire), echoHostFactory(address), echoSharedWorkerFactory("old")); err != nil {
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

// echoSharedWorker is echoWorker as the Windows worker serves hostd's runtime listener: it starts without accepting,
// accepts on "bind", releases the socket on "stop" (hostdproto.ReleaseListener) and accepts again on "resume". The
// production worker reads each line by polling its control pipe every workerControlFastPoll; that wait is added.
type echoSharedWorker struct {
	*echoWorker
	file *os.File
}

func echoSharedWorkerFactory(name string) hostdWorkerFactory {
	return func(_ context.Context, request workerStartRequest) (workerProcess, error) {
		return &echoSharedWorker{echoWorker: &echoWorker{name: name, conns: map[net.Conn]bool{}}, file: request.Listener}, nil
	}
}

func (w *echoSharedWorker) BindControlPlane(context.Context) error {
	time.Sleep(workerControlFastPoll)
	listener, err := net.FileListener(w.file)
	if err != nil {
		return err
	}
	w.listener, w.served = listener, make(chan struct{})
	go w.serve()
	return nil
}

func (w *echoSharedWorker) StopAccepting(context.Context) error {
	time.Sleep(workerControlFastPoll)
	err := hostdproto.ReleaseListener(w.listener.(*net.TCPListener))
	<-w.served
	return err
}

func (w *echoSharedWorker) ResumeAccepting(ctx context.Context) error { return w.BindControlPlane(ctx) }
