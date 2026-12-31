//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

type fakeTerminalList []session.Snapshot

// fakeTerminalMu guards the fakes: the host applies orders in parallel, as session.Manager allows.
var fakeTerminalMu sync.Mutex

func (f *fakeTerminalList) List() []session.Snapshot {
	fakeTerminalMu.Lock()
	defer fakeTerminalMu.Unlock()
	return slices.Clone(*f)
}

func (f *fakeTerminalList) ListAll() ([]session.Snapshot, bool) { return f.List(), true }

func (f *fakeTerminalList) Close(_ context.Context, id string) (session.Snapshot, error) {
	fakeTerminalMu.Lock()
	defer fakeTerminalMu.Unlock()
	for i := range *f {
		if (*f)[i].ID == id {
			(*f)[i].State, (*f)[i].Participants = session.Closed, nil
			return (*f)[i], nil
		}
	}
	return session.Snapshot{}, session.ErrSessionUnknown
}

func (f *fakeTerminalList) Delete(id string) error {
	fakeTerminalMu.Lock()
	defer fakeTerminalMu.Unlock()
	at := slices.IndexFunc(*f, func(s session.Snapshot) bool { return s.ID == id })
	if at < 0 {
		return session.ErrSessionUnknown
	}
	*f = slices.Delete(*f, at, at+1)
	return nil
}

// The server learns a native session's state from the host's own signed observation, not from an edge probe.
func TestRuntimeObservationCarriesTerminalStates(t *testing.T) {
	var sent []byte
	var body struct {
		TerminalSessions []struct {
			ID         string `json:"id"`
			State      string `json:"state"`
			Generation uint64 `json:"generation"`
			InUse      bool   `json:"in_use"`
		} `json:"terminal_sessions"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ = io.ReadAll(r.Body)
		_ = json.Unmarshal(sent, &body)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	}))
	defer server.Close()
	terminals := fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 3, Title: "vim secret-title", CWD: "/srv/secret-start", CurrentDirectory: "/srv/secret-folder", ForegroundProcess: "secret-program", Participants: []session.Participant{{AttachmentID: "at_a", AccountID: "usr_viewer", ClientID: "cli_a", Role: "viewer", ConnectedAt: time.Now()}}}}
	s := &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: &terminals}
	before, err := s.snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(body.TerminalSessions) != 1 || body.TerminalSessions[0].ID != "ts_a" || body.TerminalSessions[0].State != "running" || body.TerminalSessions[0].Generation != 3 || !body.TerminalSessions[0].InUse {
		t.Fatalf("terminal_sessions = %+v, want ts_a running at generation 3 and in use", body.TerminalSessions)
	}
	// What the terminal shows and who is in it never leave the machine this way.
	for _, private := range []string{"secret", "usr_viewer", "participants"} {
		if bytes.Contains(sent, []byte(private)) {
			t.Fatalf("the observation tells the server %q: %s", private, sent)
		}
	}
	// The last one leaving changes the observation; another joining somebody already there does not.
	terminals[0].Participants = append(terminals[0].Participants, session.Participant{AttachmentID: "at_b"})
	if two, err := s.snapshot(context.Background(), 0); err != nil || two.digest != before.digest {
		t.Fatalf("a second person changed the observation: %v", err)
	}
	terminals[0].Participants = nil
	if left, err := s.snapshot(context.Background(), 0); err != nil || left.digest == before.digest {
		t.Fatalf("the last one leaving did not change the observation: %v", err)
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
	want := []reported{{"ts_closed", "closed"}, {"ts_kept", "running"}, {"ts_deleted", "deleted"}}
	if len(reports) != 2 || !slices.Equal(reports[1], want) {
		t.Fatalf("reports = %+v, want a second report right away with %+v", reports, want)
	}
	// A session still being deleted is not named as deleted yet.
	terminals = fakeTerminalList{{ID: "ts_deleting", State: session.Deleted}}
	if snapshot, err := s.snapshot(context.Background(), 0); err != nil || strings.Contains(string(snapshot.body), "ts_deleting") {
		t.Fatalf("a session being deleted is reported: %s, %v", snapshot.body, err)
	}
	// A list that lacks terminals says so, and a whole one does not.
	for want, list := range map[string]interface {
		ListAll() ([]session.Snapshot, bool)
		Close(context.Context, string) (session.Snapshot, error)
		Delete(string) error
	}{`"terminal_sessions_partial":true`: &partialTerminals{terminals}, `"terminal_sessions":[]`: &terminals} {
		s.terminals = list
		snapshot, err := s.snapshot(context.Background(), 0)
		if err != nil || !strings.Contains(string(snapshot.body), want) || strings.Contains(string(snapshot.body), "partial") != strings.Contains(want, "partial") {
			t.Fatalf("want %s: %s, %v", want, snapshot.body, err)
		}
	}
	s.terminals = &terminals
	// A list that could not be read says nothing.
	terminals = nil
	if snapshot, err := s.snapshot(context.Background(), 0); err != nil || !strings.Contains(string(snapshot.body), `"terminal_sessions":null`) {
		t.Fatalf("a failed list is reported as %s, %v", snapshot.body, err)
	}
	// The last session is deleted too: the host still says so ([]), so the server can settle the delete.
	terminals = fakeTerminalList{}
	if snapshot, err := s.snapshot(context.Background(), 0); err != nil || !json.Valid(snapshot.body) || !strings.Contains(string(snapshot.body), `"terminal_sessions":[]`) {
		t.Fatalf("an empty session list is not reported: %s, %v", snapshot.body, err)
	}
}

// stubbornTerminals is a host whose shells never end (Close fails); stuckTerminals one whose Close succeeds but leaves
// the session running, and which lists only its first session.
type stubbornTerminals struct{ fakeTerminalList }

func (*stubbornTerminals) Close(context.Context, string) (session.Snapshot, error) {
	return session.Snapshot{}, errors.New("shell did not end")
}

type stuckTerminals struct{ fakeTerminalList }

func (*stuckTerminals) Close(context.Context, string) (session.Snapshot, error) {
	return session.Snapshot{}, nil
}

// leftOutTerminals is ordered to delete only sessions the list left out, which the router's Close does not find.
type leftOutTerminals struct{ stuckTerminals }

func (*leftOutTerminals) Close(_ context.Context, id string) (session.Snapshot, error) {
	if id == "ts_dead" { // its process has ended and cannot be started
		return session.Snapshot{}, session.ErrOwnerUnavailable
	}
	return session.Snapshot{}, session.ErrSessionUnknown
}

func (f *leftOutTerminals) Delete(id string) error {
	if id == "ts_failing" {
		return session.ErrOwnerUnavailable
	}
	return f.fakeTerminalList.Delete(id)
}

func (f *stuckTerminals) ListAll() ([]session.Snapshot, bool) { return f.fakeTerminalList[:1], true }

type partialTerminals struct{ fakeTerminalList }

func (f *partialTerminals) ListAll() ([]session.Snapshot, bool) { return f.List(), false }

// Orders never hold back the rest of the answer: a shell that will not end still lets the heartbeat be accepted (its
// receipt, written after the policies, exists), a close that changes nothing on the server is sent again at most once, not
// in a loop. A session the observation did not list is not closed, but deleted, and that is reported once; so is one the
// host does not have, and not one whose delete failed.
func TestRuntimeObservationTerminalOrdersNeverHoldBackTheAnswer(t *testing.T) {
	sends := 0
	var deleted [][]string
	orderOnce := false
	orders := []map[string]string{{"id": "ts_a", "action": "close"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends++
		var body struct {
			TerminalSessions []struct{ ID, State string } `json:"terminal_sessions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var named []string
		for _, terminal := range body.TerminalSessions {
			if terminal.State == "deleted" {
				named = append(named, terminal.ID)
			}
		}
		slices.Sort(named)
		deleted = append(deleted, named)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"terminal_session_orders": orders}})
		if orderOnce {
			orders = nil
		}
	}))
	defer server.Close()
	sender := func(terminals interface {
		ListAll() ([]session.Snapshot, bool)
		Close(context.Context, string) (session.Snapshot, error)
		Delete(string) error
	}, receipt string) *runtimeObservationSender {
		return &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
			tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: terminals, receiptPath: receipt, workerGeneration: 1}
	}
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	stubborn := &stubbornTerminals{fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 1}}}
	if err := sender(stubborn, receipt).Send(context.Background()); err != nil {
		t.Fatalf("a shell that will not end failed the heartbeat: %v", err)
	}
	if _, err := os.Stat(receipt); err != nil || sends != 1 {
		t.Fatalf("receipt %v after %d sends; want the heartbeat accepted once", err, sends)
	}
	sends = 0
	orders = append(orders, map[string]string{"id": "ts_unlisted", "action": "close"})
	stuck := &stuckTerminals{fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 1}, {ID: "ts_unlisted", State: session.Running}}}
	if err := sender(stuck, "").Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sends != 2 {
		t.Fatalf("%d sends for a close the server keeps ordering; want the observation and one report after it", sends)
	}
	if len(stuck.fakeTerminalList) != 2 {
		t.Fatalf("an unlisted session ordered closed was deleted: %+v", stuck.fakeTerminalList)
	}

	sends, deleted, orderOnce = 0, nil, true
	orders = []map[string]string{{"id": "ts_unlisted", "action": "delete"}, {"id": "ts_gone", "action": "delete"}, {"id": "ts_failing", "action": "delete"}, {"id": "ts_dead", "action": "delete"}}
	leftOut := &leftOutTerminals{stuckTerminals{fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 1}, {ID: "ts_unlisted", State: session.Closed}, {ID: "ts_failing", State: session.Closed}, {ID: "ts_dead", State: session.Closed}}}}
	s := sender(leftOut, "")
	if err := s.Send(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(leftOut.fakeTerminalList) != 2 || sends != 2 || deleted[0] != nil || !slices.Equal(deleted[1], []string{"ts_dead", "ts_gone", "ts_unlisted"}) {
		t.Fatalf("%d sends name %v as deleted, the host keeps %+v; want ts_unlisted and ts_dead deleted, and named with ts_gone in the second", sends, deleted, leftOut.fakeTerminalList)
	}
	if snapshot, err := s.snapshot(context.Background(), 0); err != nil || strings.Contains(string(snapshot.body), `"deleted"`) {
		t.Fatalf("deleted terminals are named again: %s, %v", snapshot.body, err)
	}
}

// blockedTerminals is a host whose Close hangs, ignoring its context (a shell stuck in a PTY write), until released.
type blockedTerminals struct {
	fakeTerminalList
	release chan struct{}
	closes  atomic.Int32
}

func (b *blockedTerminals) Close(context.Context, string) (session.Snapshot, error) {
	b.closes.Add(1)
	<-b.release
	return session.Snapshot{}, nil
}

// A close that hangs never stalls the observation past its deadline (heartbeats would stop and the machine show
// offline), and the hung session is not ordered again while its order still runs. A session still starting is not
// ordered (Close refuses it). A failed re-send after an accepted observation is not a failure.
func TestRuntimeObservationTerminalOrdersAreBoundedByTheObservation(t *testing.T) {
	var sends atomic.Int32
	var failResend atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sends.Add(1) > 1 && failResend.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"terminal_session_orders": []map[string]string{{"id": "ts_hung", "action": "close"}, {"id": "ts_starting", "action": "close"}}}})
	}))
	defer server.Close()
	blocked := &blockedTerminals{fakeTerminalList: fakeTerminalList{{ID: "ts_hung", State: session.Running, Generation: 1}, {ID: "ts_starting", State: session.Creating}}, release: make(chan struct{})}
	s := &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: blocked}
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		started := time.Now()
		err := s.Send(ctx)
		cancel()
		if err != nil || time.Since(started) > 2*time.Second {
			t.Fatalf("observation with a hung close: %v after %v; want accepted within its deadline", err, time.Since(started))
		}
	}
	if closes := blocked.closes.Load(); closes != 1 {
		t.Fatalf("%d closes; want the hung session ordered once and the starting one not at all", closes)
	}
	close(blocked.release)

	sends.Store(0)
	failResend.Store(true)
	stuck := &stuckTerminals{fakeTerminalList{{ID: "ts_hung", State: session.Running, Generation: 1}}}
	s = &runtimeObservationSender{endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: stuck}
	if err := s.Send(context.Background()); err != nil || sends.Load() != 2 {
		t.Fatalf("a failed re-send after an accepted observation: %v after %d sends; want nil after 2", err, sends.Load())
	}
}

// An attach or detach is told to the observation, which sends it within attachmentSettle: not at the next state poll,
// and not at all when the same terminals are still in use.
func TestAttachSendsTheObservationOnlyWhenUseChanged(t *testing.T) {
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	}))
	defer server.Close()
	terminals := fakeTerminalList{{ID: "ts_a", State: session.Running, Generation: 1}}
	sender := &runtimeObservationSender{recorded: make(chan struct{}), endpoint: server.URL, machineID: "machine_a", environmentID: "env_a", reporterVersion: "2026.11.1.1",
		tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(), terminals: &terminals}
	attached := make(chan struct{}, 1)
	notices := attachmentNotices{Service: noAttachments{}, changed: func() { attached <- struct{}{} }}
	service := &runtimeObservationService{sender: sender, interval: time.Hour, timeout: time.Second, attached: attached}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Shutdown(context.Background()) }()
	wait := func(want int32) {
		t.Helper()
		time.Sleep(attachmentSettle + 500*time.Millisecond)
		if got := sends.Load(); got != want {
			t.Fatalf("%d observations sent, want %d", got, want)
		}
	}
	wait(1)
	fakeTerminalMu.Lock()
	terminals[0].Participants = []session.Participant{{AttachmentID: "at_a"}}
	fakeTerminalMu.Unlock()
	_, _ = notices.AttachParticipant("ts_a", session.Participant{}, 0)
	wait(2)
	_ = notices.Detach("ts_a", "at_gone") // nothing changed
	wait(2)
}

// noAttachments is a session service that accepts an attach and a detach.
type noAttachments struct{ session.Service }

func (noAttachments) AttachParticipant(string, session.Participant, uint64) (session.AttachResult, error) {
	return session.AttachResult{}, nil
}

func (noAttachments) Detach(string, string) error { return nil }
