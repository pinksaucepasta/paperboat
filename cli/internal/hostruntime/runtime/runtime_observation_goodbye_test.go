//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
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

// The caller's context ends together with the service on `pb service stop` (the worker is being stopped): the
// goodbye is still sent, on a context of its own, or the machine shows online until the server's OfflineAfter.
func TestGoodbyeIsSentWhenTheShutdownContextIsAlreadyCanceled(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	defer server.Close()
	sender := &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client()}
	service := &runtimeObservationService{sender: sender, interval: 1 << 40, heartbeat: 1 << 40, timeout: 5 * time.Second, ownerStopped: func() bool { return true }}
	done := make(chan struct{}) // the loop is still ending when the canceled context is looked at
	service.cancel, service.done = func() {}, done
	defer close(done)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Shutdown = %v, want the canceled context reported", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || bodies[0]["offline"] != true {
		t.Fatalf("posts %v, want the one offline goodbye", bodies)
	}
}
