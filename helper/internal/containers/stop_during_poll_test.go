package containers

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A stop that arrives while the supervise poll is running kills the poll's docker command. Run
// must report the stop, not that command's failure (CI, 2026-11-30: a supervisor stopped during a
// poll returned "inspect runtime container ownership failed"). The fake docker holds the first
// inspect after readiness open, so the stop always lands inside a poll.
func TestStopDuringSupervisePollReportsCancellation(t *testing.T) {
	dir := t.TempDir()
	component := filepath.Join(dir, "relay")
	if err := os.Mkdir(component, 0700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now().UTC()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": NodeReadiness{NodeID: "fixture-node", Capability: "relay", Ready: true, ProcessEpoch: "fixture-epoch", ServerTime: now, ValidUntil: new(now.Add(time.Minute))}})
	}))
	t.Cleanup(server.Close)
	ca := filepath.Join(component, "ca.pem")
	args, err := json.Marshal([]string{"-node-id", "fixture-node", "-control-url", server.URL, "-control-ca", ca})
	if err != nil {
		t.Fatal(err)
	}
	for path, b := range map[string][]byte{
		ca: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
		filepath.Join(component, "runtime.credential"): []byte(strings.Repeat("c", 48)),
		filepath.Join(component, "runtime.args"):       args,
	} {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}

	bin := t.TempDir()
	hold, held := filepath.Join(bin, "hold"), filepath.Join(bin, "held")
	image := "sha256:" + strings.Repeat("a", 64)
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
image) echo '%[1]s' ;;
container) echo listed ;;
inspect)
  if mv '%[3]s' '%[4]s' 2>/dev/null; then exec sleep 30; fi
  echo '{"owner":"%[2]s","running":true,"image_id":"%[1]s","spec":"'"$(cat '%[5]s')"'"}' ;;
esac
`, image, installationOwner(dir), hold, held, filepath.Join(bin, "spec"))
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The serving container was started with this installation's arguments, so the supervisor adopts it.
	spec, err := (&Launcher{StateDir: dir, Images: Images{Relay: image}}).runtimeSpec(t.Context(), "relay", image)
	if err != nil || os.WriteFile(filepath.Join(bin, "spec"), []byte(spec), 0600) != nil {
		t.Fatal("runtime spec", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	output := writerFunc(func(p []byte) (int, error) {
		if strings.HasSuffix(string(p), " container ready.\n") {
			if err := os.WriteFile(hold, nil, 0600); err != nil {
				t.Error(err)
			}
		}
		return len(p), nil
	})
	done := make(chan error, 1)
	go func() {
		launcher := Launcher{StateDir: dir, Images: Images{Relay: image}}
		done <- launcher.Run(ctx, "relay", component, output)
	}()
	deadline := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(held); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("supervisor stopped on its own: ", err)
		case <-deadline:
			t.Fatal("the supervise poll never started")
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("stop during a poll returned %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not stop")
	}
}
