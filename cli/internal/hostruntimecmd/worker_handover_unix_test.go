//go:build darwin || linux

package hostruntimecmd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

const hostdGenerationHelperEnv = "PAPERBOAT_TEST_HOSTD_OLD_GENERATION"

// L15 (update drops SSH terminals, cuts streams, refuses connections for up to 10 s): a host child restarted for an
// update or reinstall must take the runtime listener over from the generation still serving. The old generation runs
// in its own process, as after paperboatd restarts: a connection it accepted before the handover keeps working until
// it finishes, every connection dialed throughout is accepted, and the old generation exits once its last connection
// is done. Before the fix the new generation could not bind the busy runtime address at all.
func TestHostdUpdateKeepsConnectionsAndAcceptsThroughout(t *testing.T) {
	t.Setenv(hostruntime.ListenAddressEnv, "") // hostd sets it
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
		done <- runHostdWith(ctx, output, hostdGenerationConfig(root, nil), takeoverHostFactory(), echoWorkerFactory("new"))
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
