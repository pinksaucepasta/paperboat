//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// `pb service stop`: the worker's final observation is the signed offline goodbye, so the server marks the machine
// offline at once; without the owner stop it stays the ordinary final observation.
func TestFinalObservationIsTheOfflineGoodbyeOnlyAfterAnOwnerStop(t *testing.T) {
	for _, stopped := range []bool{true, false} {
		var mu sync.Mutex
		var bodies []map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			if r.Header.Get("X-Paperboat-Machine-Proof") == "" {
				t.Error("goodbye sent without the machine proof")
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"data":{}}`))
		}))
		sender := &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
			tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client()}
		service := &runtimeObservationService{sender: sender, interval: 1 << 40, heartbeat: 1 << 40, timeout: 1 << 32, ownerStopped: func() bool { return stopped }}
		done := make(chan struct{})
		close(done)
		service.cancel, service.done = func() {}, done
		if err := service.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		server.Close()
		if len(bodies) != 1 {
			t.Fatalf("stopped=%v: %d posts", stopped, len(bodies))
		}
		if got := bodies[0]["offline"] == true; got != stopped {
			t.Fatalf("stopped=%v: final body %v", stopped, bodies[0])
		}
		if stopped && (bodies[0]["environment_id"] != "env_a" || bodies[0]["resource_id"] != "machine_a" || bodies[0]["sampled_at"] == nil || len(bodies[0]) != 5) {
			t.Fatalf("goodbye body %v", bodies[0])
		}
	}
}
