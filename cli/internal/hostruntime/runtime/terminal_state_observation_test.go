//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

type fakeTerminalList []session.Snapshot

func (f *fakeTerminalList) List() []session.Snapshot { return *f }

func (f *fakeTerminalList) Close(_ context.Context, id string) (session.Snapshot, error) {
	for i := range *f {
		if (*f)[i].ID == id {
			(*f)[i].State, (*f)[i].Participants = session.Closed, nil
			return (*f)[i], nil
		}
	}
	return session.Snapshot{}, session.ErrSessionUnknown
}

func (f *fakeTerminalList) Delete(id string) error {
	at := slices.IndexFunc(*f, func(s session.Snapshot) bool { return s.ID == id })
	if at < 0 {
		return session.ErrSessionUnknown
	}
	*f = slices.Delete(*f, at, at+1)
	return nil
}

// The server learns a native session's state from the host's own signed observation, not from an edge probe.
func TestRuntimeObservationCarriesTerminalStates(t *testing.T) {
	var body struct {
		TerminalSessions []struct {
			ID           string `json:"id"`
			State        string `json:"state"`
			Generation   uint64 `json:"generation"`
			Participants []struct {
				AccountID string `json:"account_id"`
			} `json:"participants"`
		} `json:"terminal_sessions"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	}))
	defer server.Close()
	terminals := fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 3, Participants: []session.Participant{{AttachmentID: "at_a", AccountID: "usr_viewer", ClientID: "cli_a", Role: "viewer", ConnectedAt: time.Now()}}}}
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
	// Who is attached travels with the state, so participant lists need no edge.
	if p := body.TerminalSessions[0].Participants; len(p) != 1 || p[0].AccountID != "usr_viewer" {
		t.Fatalf("participants = %+v, want the attached viewer", p)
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

// A session a user closed or deleted is closed or deleted on the host from the observation's answer (no edge), and the
// host reports the result at once so the server settles the operation.
func TestRuntimeObservationAppliesTerminalSessionOrders(t *testing.T) {
	type reported struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	var reports [][]reported
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TerminalSessions []reported `json:"terminal_sessions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		reports = append(reports, body.TerminalSessions)
		data := map[string]any{}
		if len(reports) == 1 {
			data["terminal_session_orders"] = []map[string]string{{"id": "ts_closed", "action": "close"}, {"id": "ts_deleted", "action": "delete"}, {"id": "ts_gone", "action": "close"}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	terminals := fakeTerminalList{{ID: "ts_closed", State: session.Running, Generation: 1}, {ID: "ts_deleted", State: session.Closed, Generation: 1}, {ID: "ts_kept", State: session.Running, Generation: 1}}
	s := &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: &terminals}
	if err := s.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []reported{{"ts_closed", "closed"}, {"ts_kept", "running"}}
	if len(reports) != 2 || !slices.Equal(reports[1], want) {
		t.Fatalf("reports = %+v, want a second report right away with %+v", reports, want)
	}
	// The last session is deleted too: the host still says so ([]), so the server can settle the delete.
	terminals = fakeTerminalList{}
	if snapshot, err := s.snapshot(context.Background(), 0); err != nil || !json.Valid(snapshot.body) || !strings.Contains(string(snapshot.body), `"terminal_sessions":[]`) {
		t.Fatalf("an empty session list is not reported: %s, %v", snapshot.body, err)
	}
}
