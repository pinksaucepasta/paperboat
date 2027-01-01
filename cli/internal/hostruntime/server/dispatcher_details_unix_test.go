//go:build linux || darwin

package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// privateSessions holds terminals with something to hide; "stalled" never answers.
type privateSessions struct {
	session.Service
	closed  []string
	release chan struct{}
	stalled atomic.Int32 // reads of the silent terminal
}

func (s *privateSessions) Snapshot(id string) (session.Snapshot, error) {
	return s.SnapshotAtGeneration(id, 0)
}

func (s *privateSessions) SnapshotAtGeneration(id string, _ uint64) (session.Snapshot, error) {
	switch id {
	case "stalled":
		s.stalled.Add(1)
		<-s.release
	case "gone":
		return session.Snapshot{}, session.ErrSessionUnknown
	}
	return session.Snapshot{ID: id, Name: "api server", CWD: "/srv/secret-start", Title: "vim secret-title", CurrentDirectory: "/srv/secret-folder", ForegroundProcess: "secret-program", Dimensions: pty.Dimensions{Columns: 80, Rows: 24}, State: session.Running, Generation: 3,
		Participants: []session.Participant{{AttachmentID: "at_1", AccountID: "usr_secret_guest", ClientID: "cli_1", Role: "viewer", ConnectedAt: time.Unix(1, 0)}}}, nil
}

func (s *privateSessions) Close(_ context.Context, id string) (session.Snapshot, error) {
	s.closed = append(s.closed, id)
	snapshot, _ := s.SnapshotAtGeneration(id, 0)
	snapshot.State = session.Closed
	return snapshot, nil
}

func detailsDispatcher(t *testing.T) (*Dispatcher, *privateSessions) {
	t.Helper()
	dispatcher, _ := execDispatcher(t)
	sessions := &privateSessions{Service: dispatcher.config.Sessions, release: make(chan struct{})}
	t.Cleanup(func() { close(sessions.release) })
	dispatcher.config.Sessions = sessions
	return dispatcher, sessions
}

func detailsClaims(people bool, ids ...string) auth.Claims {
	scope := ""
	if people {
		scope = terminaldetails.ScopePeople
	}
	return auth.Claims{CredentialClass: terminaldetails.CredentialClass, Scope: terminaldetails.Scopes(scope), EnvironmentID: "env_1", MachineID: "machine_1", UserID: "usr_1", AccountID: "usr_1", AssignmentID: "access_1", RequestHash: terminaldetails.SessionsHash(ids)}
}

func readDetails(t *testing.T, d *Dispatcher, authorization Authorization, ids ...string) (terminaldetails.Answer, string) {
	t.Helper()
	payload, _ := json.Marshal(terminaldetails.Request{Action: terminaldetails.Action, SessionIDs: ids})
	outcome := d.Handle(context.Background(), authorization, terminaldetails.Capability, payload)
	var answer terminaldetails.Answer
	if outcome.ErrorCode == "" {
		if err := json.Unmarshal(outcome.Result, &answer); err != nil {
			t.Fatal(err)
		}
	}
	return answer, outcome.ErrorCode
}

// The machine tells the holder of a grant what the named terminals show, and who is in them only with that scope.
func TestTerminalDetailsAnswerExactlyTheGrant(t *testing.T) {
	d, sessions := detailsDispatcher(t)
	answer, code := readDetails(t, d, Authorization{Value: detailsClaims(true, "one", "gone", "stalled")}, "one", "gone", "stalled")
	if code != "" || len(answer.Sessions) != 1 {
		t.Fatalf("details %q %+v: a missing or silent terminal must leave out only itself", code, answer)
	}
	one := answer.Sessions[0]
	if one.SessionID != "one" || one.Title != "vim secret-title" || one.CurrentDirectory != "/srv/secret-folder" || one.ForegroundProcess != "secret-program" || one.Columns != 80 || one.Participants == nil || len(*one.Participants) != 1 || (*one.Participants)[0].AccountID != "usr_secret_guest" {
		t.Fatalf("details = %+v", one)
	}
	if answer, code = readDetails(t, d, Authorization{Value: detailsClaims(false, "one")}, "one"); code != "" || len(answer.Sessions) != 1 || answer.Sessions[0].Participants != nil {
		t.Fatalf("without the people scope: %q %+v", code, answer)
	}
	// Who does not manage the terminal is told no account but their own.
	others := detailsClaims(true, "one")
	others.Scope = terminaldetails.Scopes(terminaldetails.ScopeOthers)
	for viewer, want := range map[string]string{"usr_1": terminaldetails.PersonID("one", "usr_secret_guest"), "usr_secret_guest": "usr_secret_guest"} {
		others.UserID, others.AccountID = viewer, viewer
		if answer, code = readDetails(t, d, Authorization{Value: others}, "one"); code != "" || len(answer.Sessions) != 1 || (*answer.Sessions[0].Participants)[0].AccountID != want {
			t.Fatalf("%s was told %q %+v, want %s", viewer, code, answer, want)
		}
	}
	// A silent terminal is read once, however often a grant is used.
	if _, code = readDetails(t, d, Authorization{Value: detailsClaims(true, "stalled")}, "stalled"); code != "" || sessions.stalled.Load() != 1 {
		t.Fatalf("a silent terminal was read %d times (%q)", sessions.stalled.Load(), code)
	}
	many := make([]string, terminaldetails.MaxSessions+1)
	for i := range many {
		many[i] = strings.Repeat("s", i+1)
	}
	for name, refused := range map[string]struct {
		authorization Authorization
		ids           []string
	}{
		"another terminal":  {Authorization{Value: detailsClaims(true, "one")}, []string{"two"}},
		"one more terminal": {Authorization{Value: detailsClaims(true, "one")}, []string{"one", "two"}},
		"none":              {Authorization{Value: detailsClaims(true)}, nil},
		"too many":          {Authorization{Value: detailsClaims(true, many...)}, many},
		"no grant":          {Authorization{TerminalRole: TerminalRoleOwner}, []string{"one"}},
		"the server":        {Authorization{ControlPlane: true, Value: detailsClaims(true, "one")}, []string{"one"}},
	} {
		if _, code := readDetails(t, d, refused.authorization, refused.ids...); code != "not_found_or_forbidden" {
			t.Errorf("%s: %q", name, code)
		}
	}
}

type fixedAuthorizer struct {
	authorization Authorization
	err           error
}

func (a fixedAuthorizer) Authorize(_ context.Context, frame protocol.Frame) (Authorization, error) {
	if frame.Capability != terminaldetails.Capability {
		return Authorization{}, errors.New("unexpected capability")
	}
	return a.authorization, a.err
}

// On a browser's machine channel the request brings the grant, which must verify and be the channel's person's.
func TestMachineChannelTerminalDetailsNeedTheirPersonsGrant(t *testing.T) {
	d, _ := detailsDispatcher(t)
	d.config.Grants = func(token string) (Authorizer, error) {
		if token != "grant" {
			return fixedAuthorizer{err: errors.New("bad signature")}, nil
		}
		return fixedAuthorizer{authorization: Authorization{UserID: "usr_1", Value: detailsClaims(true, "one")}}, nil
	}
	ask := func(user, grant string) string {
		payload, _ := json.Marshal(machinechannel.Request{Action: terminaldetails.Action, SessionIDs: []string{"one"}, Grant: grant})
		outcome := d.Handle(context.Background(), Authorization{BrowserMachine: true, UserID: user}, machinechannel.Capability, payload)
		if outcome.ErrorCode == "" && !strings.Contains(string(outcome.Result), "secret-folder") {
			t.Fatalf("answer without details: %s", outcome.Result)
		}
		return outcome.ErrorCode
	}
	if code := ask("usr_1", "grant"); code != "" {
		t.Fatalf("own grant refused: %s", code)
	}
	for name, code := range map[string]string{"another person's grant": ask("usr_2", "grant"), "an unsigned grant": ask("usr_1", "forged"), "no grant": ask("usr_1", "")} {
		if code != "not_found_or_forbidden" {
			t.Errorf("%s: %q", name, code)
		}
	}
}

// The server reaches a machine in plain form through an edge: it may start, look at, close and delete a terminal, and is
// never told what the terminal shows, where it is, what runs in it or who is attached.
func TestThePlainRouteTellsTheServerNothingPrivate(t *testing.T) {
	d, sessions := detailsDispatcher(t)
	server := Authorization{ControlPlane: true, ClientID: "control-plane", SessionID: "one", TerminalRole: TerminalRoleOwner}
	for _, action := range []string{"snapshot", "close"} {
		payload, _ := json.Marshal(map[string]string{"action": action, "session_id": "one"})
		outcome := d.Handle(context.Background(), server, "terminal.v1", payload)
		var fields map[string]any
		if outcome.ErrorCode != "" || json.Unmarshal(outcome.Result, &fields) != nil || fields["id"] != "one" || fields["state"] == nil || fields["generation"] == nil {
			t.Fatalf("%s = %q %s", action, outcome.ErrorCode, outcome.Result)
		}
		for name := range fields {
			if !slices.Contains(controlPlaneFields, name) {
				t.Errorf("%s tells the server %q", action, name)
			}
		}
		if strings.Contains(string(outcome.Result), "secret") {
			t.Errorf("%s tells the server something private: %s", action, outcome.Result)
		}
	}
	if !slices.Equal(sessions.closed, []string{"one"}) {
		t.Fatalf("closed %v", sessions.closed)
	}
	for _, action := range []string{"list", "get", "attach", "replay", "snapshots", "record-start"} {
		payload, _ := json.Marshal(map[string]string{"action": action, "session_id": "one"})
		if outcome := d.Handle(context.Background(), server, "terminal.v1", payload); outcome.ErrorCode != "not_found_or_forbidden" {
			t.Errorf("%s over the plain route = %q", action, outcome.ErrorCode)
		}
	}
}
