package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// TestE2EAndroidStack is the stack half of the Android end-to-end job (tools/android-e2e/run.sh): TestE2ECore's real
// server, managed edge (Pebble certificates) and two paired machines (e2e-a, e2e-b), brought up the same way, but kept
// running for an emulator to drive instead of asserted and torn down. Each machine serves its own name on
// 127.0.0.1:8000 (a port the daemon publishes), and e2e-a has one preview and one tunnel. It writes
// PAPERBOAT_E2E_ANDROID_DIR/ready.json (what the emulator side needs) and runs until PAPERBOAT_E2E_ANDROID_DIR/android-stop
// exists. A failing step writes failed.txt (the step's name and error) and ends the test; the stack's logs stay in the directory.
func TestE2EAndroidStack(t *testing.T) {
	dir := os.Getenv("PAPERBOAT_E2E_ANDROID_DIR")
	if dir == "" {
		t.Skip("Android end-to-end stack only: tools/android-e2e/run.sh")
	}
	if err := db.ValidateIsolatedTestDSN(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"), os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	seed, id := make([]byte, 32), make([]byte, 4)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	port, internal := freePort(t, "0.0.0.0"), freePort(t, "127.0.0.1")
	for internal == port {
		internal = freePort(t, "127.0.0.1")
	}
	e := &e2eCore{t: t, id: hex.EncodeToString(id), root: root, work: dir, host: "e2e-server.example.test", port: port,
		internal: "127.0.0.1:" + internal, mintKey: "e2e:" + base64.RawURLEncoding.EncodeToString(seed), machines: []string{"e2e-a", "e2e-b"}}
	e.ports = allocateE2EPorts(t, "127.0.0.1", port, internal)
	t.Cleanup(e.cleanup)
	// A step's failure is the stack's whole answer: the shell side reads failed.txt instead of waiting for ready.json.
	defer func() {
		if t.Failed() {
			_ = os.WriteFile(filepath.Join(dir, "failed.txt"), []byte("the stack did not come up: see stack.log\n"), 0o600)
		}
	}()

	e.step("host", e.checkHost)
	e.step("certificates", e.certificates)
	e.step("build pb", e.buildPB)
	e.step("build edge and relay", e.buildEdge)
	e.step("pebble", e.startPebble)
	e.step("pebble roots", e.pebbleRoots)
	e.step("CAA resolver", e.startCAAResolver)
	e.step("server start", func() error { return e.startServer(true) })
	e.step("edge start", e.startEdge)
	e.step("edge claim", e.claimEdge)
	e.step("machine image", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		build := exec.CommandContext(ctx, "docker", "build", "--progress=plain", "--network=host", "-t", "paperboat-e2e-machine", "-f", "tools/e2e/machine.Dockerfile", "tools/e2e")
		build.Dir = e.root
		if out, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("docker build: %w: %s", err, lastBytes(string(out), 4000))
		}
		return nil
	})
	for _, name := range e.machines {
		e.step("machine "+name, func() error { return e.startMachine(name) })
		e.step("pair "+name, func() error { return e.pair(name) })
	}
	a, b := e.machines[0], e.machines[1]
	e.step("exec "+a+" -> "+b, func() error {
		return waitFor(2*time.Minute, func() error { return e.pbWant("ready", a, "exec", b, "--", "echo", "ready") })
	})
	for _, name := range e.machines {
		e.step("serve "+name+" on 8000", func() error { return e.serveMarker(name, "8000", name) })
	}
	e.step("preview of "+a, func() error {
		return e.publication("android", a, "preview", "8080", "--background", "--ttl", "120m", "--json")
	})
	e.step("tunnel of "+a, func() error {
		return e.publication("android", a, "tunnel", "8081", "--ephemeral", "--background", "--json")
	})

	containers := map[string]string{}
	for _, name := range e.machines {
		containers[name] = e.ctr(name)
	}
	ready, _ := json.Marshal(map[string]any{
		"host": e.host, "port": e.port, "gateway": e.gateway, "dir": dir, "ca": filepath.Join(dir, "ca.pem"),
		"roots": filepath.Join(dir, "server-roots.pem"), "machines": e.machines, "containers": containers,
		"session": e2eSession, "csrf": e2eCSRF, "edge_pid": e.edge.Process.Pid, "internal": e.internal, "local_domain": "local.example.test", // the edge-stopped flows end it
	})
	if err := os.WriteFile(filepath.Join(dir, "ready.json.tmp"), ready, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "ready.json.tmp"), filepath.Join(dir, "ready.json")); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "android-stop")); err == nil {
			return
		}
		select {
		case err := <-e.serverDone: // the server is the stack: its death ends the run
			e.serverDone <- err
			t.Fatalf("the server stopped: %v", err)
		case <-time.After(time.Second):
		}
	}
}
