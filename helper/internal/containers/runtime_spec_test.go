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

// 12-17 (anvit, eu-1, us-west-1): pbh update re-exported the relay's runtime.args with -tunnel-listen, but the new
// supervisor adopted the running relay because only its image was compared, so nothing listened on the relay's
// carrier-tunnel port (edgeports.RelayTunnel) until a manual pbh restart relay. A running container whose start arguments or deployment changed is replaced; one with the same is
// adopted.
func TestSupervisorReplacesAContainerStartedWithOtherArguments(t *testing.T) {
	for name, change := range map[string]string{"changed arguments": "runtime.args", "changed deployment": "deployment.json", "same arguments": ""} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			component := filepath.Join(dir, "relay")
			if err := os.Mkdir(component, 0700); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			runs, label := filepath.Join(bin, "runs"), filepath.Join(bin, "label")
			// Each started container serves a new process epoch, so readiness tells a replacement from the one serving.
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				count, _ := os.ReadFile(runs)
				now := time.Now().UTC()
				_ = json.NewEncoder(w).Encode(map[string]any{"data": NodeReadiness{NodeID: "fixture-node", Capability: "relay", Ready: true, ProcessEpoch: fmt.Sprintf("epoch-%d", len(count)), ServerTime: now, ValidUntil: new(now.Add(time.Minute))}})
			}))
			t.Cleanup(server.Close)
			ca := filepath.Join(component, "ca.pem")
			writeArgs := func(extra ...string) {
				b, err := json.Marshal(append([]string{"-node-id", "fixture-node", "-control-url", server.URL, "-control-ca", ca}, extra...))
				if err == nil {
					err = os.WriteFile(filepath.Join(component, "runtime.args"), b, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			writeArgs()
			if os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600) != nil ||
				os.WriteFile(filepath.Join(component, "runtime.credential"), []byte(strings.Repeat("c", 48)), 0600) != nil {
				t.Fatal("fixture files")
			}
			image := "sha256:" + strings.Repeat("a", 64)
			// The fake docker keeps one container: it exists once started (rm leaves it, as a restart would find it
			// again), runs the image, and carries the spec label of its last docker run.
			script := fmt.Sprintf(`#!/bin/sh
case "$1" in
image) echo '%[1]s' ;;
container) if [ -e '%[3]s' ]; then echo listed; fi ;;
inspect) echo '{"owner":"%[2]s","running":true,"image_id":"%[1]s","spec":"'"$(cat '%[4]s' 2>/dev/null)"'"}' ;;
run)
  printf x >> '%[3]s'
  : > '%[4]s'
  for a in "$@"; do case "$a" in io.paperboat.pbh-spec=*) printf '%%s' "${a#io.paperboat.pbh-spec=}" > '%[4]s' ;; esac; done ;;
esac
`, image, installationOwner(dir), runs, label)
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			supervise := func() {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				launcher := Launcher{StateDir: dir, Images: Images{Relay: image}}
				go func() {
					done <- launcher.Run(ctx, "relay", component, writerFunc(func(p []byte) (int, error) {
						if strings.HasSuffix(string(p), " container ready.\n") {
							cancel()
						}
						return len(p), nil
					}))
				}()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Fatal("supervisor stopped before it was ready: ", err)
					}
				case <-time.After(15 * time.Second):
					t.Fatal("the supervisor never became ready")
				}
			}
			supervise()     // starts the serving container
			switch change { // pbh serve re-exported what a newer pbh or a changed claim gives the runtime
			case "runtime.args":
				writeArgs("-tunnel-listen", "127.0.0.1:7276")
			case "deployment.json":
				if err := os.WriteFile(filepath.Join(component, change), []byte(`{"browser_access_enabled":true}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			supervise() // the next service start finds it running with the same image
			count, _ := os.ReadFile(runs)
			if want := map[bool]int{true: 2, false: 1}[change != ""]; len(count) != want {
				t.Fatalf("docker run called %d times, want %d", len(count), want)
			}
		})
	}
}
