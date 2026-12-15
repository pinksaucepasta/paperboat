//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

type fakeTerminalList []session.Snapshot

func (f *fakeTerminalList) List() []session.Snapshot { return *f }

// The server learns a native session's state from the host's own signed observation, not from an edge probe.
func TestRuntimeObservationCarriesTerminalStates(t *testing.T) {
	var body struct {
		TerminalSessions []struct {
			ID         string `json:"id"`
			State      string `json:"state"`
			Generation uint64 `json:"generation"`
		} `json:"terminal_sessions"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	}))
	defer server.Close()
	terminals := fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 3}}
	s := &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: &terminals}
	before, err := s.snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(body.TerminalSessions) != 1 || body.TerminalSessions[0].ID != "ts_a" || body.TerminalSessions[0].State != "running" || body.TerminalSessions[0].Generation != 3 {
		t.Fatalf("terminal_sessions = %+v, want ts_a running at generation 3", body.TerminalSessions)
	}
	// An exit changes the observation, so the state poll sends it at once instead of at the heartbeat.
	terminals[0].State = session.Exited
	after, err := s.snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if before.digest == after.digest {
		t.Fatal("an exited session did not change the observation digest")
	}
}
