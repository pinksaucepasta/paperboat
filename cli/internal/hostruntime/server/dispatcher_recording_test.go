package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordingcontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

type fakeRecordingControl struct {
	actor   string
	refusal error
	// ExecRecording's answer and what it was asked.
	execRequest *recordings.StartRequest
	execRefusal error
	execAsked   []string
}

func (f *fakeRecordingControl) StartRecording(sessionID, name string, caller recordingcontrol.Caller) (recordings.State, error) {
	actor := caller.AccountID
	f.actor = actor
	return recordings.State{ID: "rec_1", Trigger: recordings.TriggerManual, StartedBy: actor, StartedAt: time.Unix(1, 0)}, f.refusal
}
func (f *fakeRecordingControl) StopRecording(sessionID, actor string) (recordings.Meta, error) {
	f.actor = actor
	return recordings.Meta{}, f.refusal
}
func (f *fakeRecordingControl) Attached(string, string, recordingcontrol.Caller) bool { return false }
func (f *fakeRecordingControl) ExecRecording(caller recordingcontrol.Caller, manual bool) (*recordings.StartRequest, error) {
	f.execAsked = append(f.execAsked, fmt.Sprintf("%s %v", caller.AccountID, manual))
	return f.execRequest, f.execRefusal
}

// startCapture is an exec service that keeps the context of each start.
type startCapture struct {
	execprocess.Service
	starts  []context.Context
	running bool
}

func (s *startCapture) Get(string) (execprocess.ExecutionService, error) {
	if s.running {
		return nil, nil
	}
	return nil, execprocess.ErrNotFound
}

func (s *startCapture) Start(ctx context.Context, request execprocess.Request) (execprocess.ExecutionService, bool, error) {
	s.starts = append(s.starts, ctx)
	return nil, false, execprocess.ErrCapacity
}

func TestExecStartCarriesTheRecordingDecisionBesideTheRequest(t *testing.T) {
	control := &fakeRecordingControl{execRefusal: recordingcontrol.ErrForbidden}
	exec := &startCapture{}
	d := &Dispatcher{config: DispatcherConfig{Recordings: control, Exec: exec}}
	start := func(record bool) operation.Outcome {
		payload, _ := json.Marshal(map[string]any{"action": "start", "operation_id": "op_1", "argv": []string{"id"}, "record": record})
		return d.exec(context.Background(), Authorization{AccountID: "acct_1"}, payload)
	}
	if outcome := start(true); outcome.ErrorCode != wire.ErrorForbidden || len(exec.starts) != 0 {
		t.Fatalf("a refused --record: %+v, %d starts", outcome, len(exec.starts))
	}
	control.execRefusal, control.execRequest = nil, &recordings.StartRequest{Trigger: recordings.TriggerRule}
	start(false)
	if len(exec.starts) != 1 || recordings.RequestFrom(exec.starts[0]) != control.execRequest {
		t.Fatal("the recording request did not reach the start")
	}
	control.execRequest = nil
	start(false)
	if len(exec.starts) != 2 || recordings.RequestFrom(exec.starts[1]) != nil {
		t.Fatal("an unrecorded run carried a recording request")
	}
	if want := []string{"acct_1 true", "acct_1 false", "acct_1 false"}; fmt.Sprint(control.execAsked[:3]) != fmt.Sprint(want) {
		t.Fatalf("asked %v", control.execAsked)
	}
	// A retry of a run that already started replays it although --record is refused now.
	control.execRefusal, exec.running = recordingcontrol.ErrForbidden, true
	start(true)
	if len(exec.starts) != 3 || recordings.RequestFrom(exec.starts[2]) != nil {
		t.Fatal("a retried start of a running command was refused")
	}
	exec.running = false
	d.config.Recordings = nil
	if outcome := start(true); outcome.ErrorCode != wire.ErrorUnavailable || len(exec.starts) != 3 {
		t.Fatalf("--record on a host that cannot record: %+v", outcome)
	}
}

// Only a credential the server signed vouches for the workspace; a stream the host's own rules admitted says what the
// client asked for, and a resumed one nothing.
func TestRecordingCallerSaysWhoNamedTheWorkspace(t *testing.T) {
	signed := recordingCaller(Authorization{WorkspaceID: "team-a", Value: auth.Claims{WorkspaceID: "team-a"}}, "acct_1")
	asked := recordingCaller(Authorization{WorkspaceID: "team-a", Offline: true}, "acct_1")
	resumed := recordingCaller(Authorization{Resume: &TerminalResume{}}, "acct_1")
	if signed != (recordingcontrol.Caller{AccountID: "acct_1", Workspace: "team-a", Signed: true}) || asked != (recordingcontrol.Caller{AccountID: "acct_1", Workspace: "team-a"}) ||
		resumed != (recordingcontrol.Caller{AccountID: "acct_1", Resumed: true}) {
		t.Fatalf("signed %+v, asked %+v, resumed %+v", signed, asked, resumed)
	}
}

func TestRecordingActionsActAsTheAttachedAccount(t *testing.T) {
	control := &fakeRecordingControl{}
	d := &Dispatcher{config: DispatcherConfig{Recordings: control}}
	outcome := d.recordingAction(Authorization{AccountID: "acct_1"}, terminalRequest{Action: "record-start", SessionID: "s1"})
	var started struct {
		Recording recordings.State `json:"recording"`
	}
	if outcome.ErrorCode != "" || json.Unmarshal(outcome.Result, &started) != nil || started.Recording.StartedBy != "acct_1" || control.actor != "acct_1" {
		t.Fatalf("start %+v", outcome)
	}
	if outcome := d.recordingAction(Authorization{}, terminalRequest{Action: "record-start", SessionID: "s1"}); outcome.ErrorCode != "recording_forbidden" {
		t.Fatalf("an attachment without an account started a recording: %+v", outcome)
	}
	control.refusal = recordingcontrol.ErrForbidden
	if outcome := d.recordingAction(Authorization{AccountID: "acct_2"}, terminalRequest{Action: "record-stop", SessionID: "s1"}); outcome.ErrorCode != "recording_forbidden" {
		t.Fatalf("stop refusal %+v", outcome)
	}
	control.refusal = recordings.ErrNotRecording
	if outcome := d.recordingAction(Authorization{AccountID: "acct_2"}, terminalRequest{Action: "record-stop", SessionID: "s1"}); outcome.ErrorCode != "recording_inactive" {
		t.Fatalf("stop of nothing %+v", outcome)
	}
	if outcome := (&Dispatcher{}).recordingAction(Authorization{AccountID: "a"}, terminalRequest{Action: "record-start", SessionID: "s1"}); outcome.ErrorCode != "recording_unavailable" {
		t.Fatalf("a host without recordings %+v", outcome)
	}
	for _, role := range []TerminalRole{TerminalRoleOwner, TerminalRoleViewer, TerminalRoleInteractive} {
		if !browserTerminalActionAllowed(role, terminalRequest{Action: "record-start"}) || !sharedTerminalActionAllowed(role, terminalRequest{Action: "record-stop"}) {
			t.Fatalf("%s may not start or stop", role)
		}
	}
}

func TestRecordingEventIsSentOncePerChange(t *testing.T) {
	stream := &terminalOutputStream{}
	recorded := session.Snapshot{ID: "s1", Recording: &recordings.State{ID: "rec_1", Trigger: recordings.TriggerRule}}
	var event *StreamEvent
	if err := stream.recordingEvent(recorded); !errors.As(err, &event) {
		t.Fatalf("no event when recording started: %v", err)
	}
	var payload struct {
		Event     string            `json:"event"`
		SessionID string            `json:"session_id"`
		Recording *recordings.State `json:"recording"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil || payload.Event != "recording" || payload.Recording == nil || payload.Recording.ID != "rec_1" {
		t.Fatalf("payload %s", event.Payload)
	}
	if err := stream.recordingEvent(recorded); err != nil {
		t.Fatalf("repeated event: %v", err)
	}
	if err := stream.recordingEvent(session.Snapshot{ID: "s1"}); !errors.As(err, &event) || json.Unmarshal(event.Payload, &payload) != nil || payload.Recording != nil {
		t.Fatalf("no stop event: %v", err)
	}
}

type replaySessions struct {
	session.Service
	segments map[uint32][]byte
}

func (s replaySessions) Recordings() ([]recordings.Meta, error) {
	return []recordings.Meta{{ID: replayID, Segments: 2, Bytes: int64(len(s.segments[0]) + len(s.segments[1]))}}, nil
}
func (s replaySessions) RecordingSegment(id string, index uint32) ([]byte, error) {
	if segment, ok := s.segments[index]; ok && id == replayID {
		return segment, nil
	}
	return nil, recordings.ErrNotFound
}

const replayID = "rec_00000000-0000-4000-8000-000000000001"

// A replay ticket reads only its own recording, and the stream carries the declared segment files
// behind their lengths, in order, then the end event.
func TestReplayTicketReadsOnlyItsRecording(t *testing.T) {
	sessions := replaySessions{segments: map[uint32][]byte{0: bytes.Repeat([]byte("a"), 70<<10), 1: []byte("bb")}}
	d := &Dispatcher{config: DispatcherConfig{Sessions: sessions}}
	ticket := Authorization{ResourceID: replayID, Value: auth.Claims{CredentialClass: wire.CredentialClass}}
	read := func(authorization Authorization, id string) operation.Outcome {
		payload, _ := json.Marshal(map[string]string{"action": wire.ReadAction, "recording_id": id})
		return d.recordingRead(authorization, payload)
	}
	if outcome := read(ticket, "rec_00000000-0000-4000-8000-000000000002"); outcome.ErrorCode != "not_found_or_forbidden" {
		t.Fatalf("another recording: %+v", outcome)
	}
	if outcome := read(Authorization{ResourceID: replayID, Value: auth.Claims{CredentialClass: "terminal_operation"}}, replayID); outcome.ErrorCode != "not_found_or_forbidden" {
		t.Fatalf("a terminal credential read a recording: %+v", outcome)
	}
	outcome := read(ticket, replayID)
	stream, ok, err := d.openRecordingStream(ticket, outcome)
	if outcome.ErrorCode != "" || !ok || err != nil {
		t.Fatalf("read %+v %v", outcome, err)
	}
	var got []byte
	for {
		frame, err := stream.Next(context.Background())
		var end *StreamEnd
		if errors.As(err, &end) {
			break
		}
		if err != nil || frame.StartSequence != uint64(len(got)) || len(frame.Data) > 64<<10 {
			t.Fatalf("frame at %d: %v", len(got), err)
		}
		got = append(got, frame.Data...)
	}
	var want []byte
	for i := range uint32(2) {
		want = binary.BigEndian.AppendUint32(want, uint32(len(sessions.segments[i])))
		want = append(want, sessions.segments[i]...)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("stream %d bytes, want %d", len(got), len(want))
	}

	// A paced reader asks for one segment at a time and gets exactly that range.
	ranged := func(from, max uint32) operation.Outcome {
		payload, _ := json.Marshal(map[string]any{"action": wire.ReadAction, "recording_id": replayID, "from_segment": from, "max_segments": max})
		return d.recordingRead(ticket, payload)
	}
	outcome = ranged(1, 1)
	var declared recordingReadResult
	if outcome.ErrorCode != "" || json.Unmarshal(outcome.Result, &declared) != nil || declared.FromSegment != 1 || declared.Segments != 1 || declared.TotalSegments != 2 || declared.Bytes != 2 || declared.TotalBytes != 70<<10+2 {
		t.Fatalf("ranged read %+v %s", outcome, outcome.Result)
	}
	stream, _, _ = d.openRecordingStream(ticket, outcome)
	frame, err := stream.Next(context.Background())
	if err != nil || !bytes.Equal(frame.Data, []byte{0, 0, 0, 2, 'b', 'b'}) {
		t.Fatalf("ranged frame %v %v", frame.Data, err)
	}
	var end *StreamEnd
	if _, err := stream.Next(context.Background()); !errors.As(err, &end) {
		t.Fatalf("ranged stream did not end: %v", err)
	}
	for _, r := range [][2]uint32{{3, 1}, {0, maxRangedSegments + 1}, {1, 0}} {
		if outcome := ranged(r[0], r[1]); outcome.ErrorCode != "invalid_request" {
			t.Fatalf("range %v: %+v", r, outcome)
		}
	}
}

// A replay ticket's JTI is in the host's live list for as long as its stream runs, so the server's
// revocation feed reaches it: revoking it (viewer lost recording_view, left the team, machine revoked)
// ends a running replay at its next frame.
func TestRevocationEndsARunningReplay(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	clock := &credentialLifetimeClock{now: time.Now().Truncate(time.Second)}
	claims := auth.Claims{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "user", UserID: "user", AccountID: "user", JTI: "token_replay_1", IssuedAt: clock.now.Unix(), ExpiresAt: clock.now.Add(wire.TicketLifetime).Unix(), CredentialClass: wire.CredentialClass, Scope: []string{wire.Scope}, EnvironmentID: "env", MachineID: "machine", ResourceKind: wire.ResourceKind, ResourceID: replayID, CLIClientSessionID: "cli"}
	header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "paperboat-credential+jwt", "kid": "key"})
	payload, _ := json.Marshal(claims)
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	token := unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(unsigned)))
	revocations := auth.NewRevocationCache()
	verifier := auth.Verifier{Keys: credentialLifetimeKeys{public}, Clock: clock, Revocations: revocations}
	resolver := resolverFunc(func(protocol.Frame) (auth.Policy, error) {
		return auth.Policy{Issuer: claims.Issuer, Audience: claims.Audience, CredentialClass: wire.CredentialClass, Scopes: []string{wire.Scope}, EnvironmentID: "env", MachineID: "machine", MaxLifetime: wire.TicketLifetime}, nil
	})
	authorizer := &CredentialAuthorizer{Token: token, Verifier: verifier, Resolver: resolver, Revocations: revocations}
	defer authorizer.CloseAuthorization()
	payloadRead, _ := json.Marshal(map[string]string{"action": wire.ReadAction, "recording_id": replayID})
	authorization, err := authorizer.Authorize(t.Context(), protocol.Frame{Type: "request", Capability: wire.Capability, Payload: payloadRead})
	if err != nil {
		t.Fatal(err)
	}
	if live := revocations.Live(); len(live) != 1 || live[0] != claims.JTI {
		t.Fatalf("the replay ticket is not in the live list: %v", live)
	}
	d := &Dispatcher{config: DispatcherConfig{Sessions: replaySessions{segments: map[uint32][]byte{0: bytes.Repeat([]byte("a"), 200<<10), 1: []byte("bb")}}}}
	outcome := d.recordingRead(authorization, payloadRead)
	stream, _, err := d.openRecordingStream(authorization, outcome)
	if outcome.ErrorCode != "" || err != nil {
		t.Fatalf("read %+v %v", outcome, err)
	}
	if _, err := stream.Next(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Past the ticket's expiry the admitted replay still streams; only a revocation ends it.
	clock.now = clock.now.Add(2 * wire.TicketLifetime)
	if _, err := stream.Next(t.Context()); err != nil {
		t.Fatalf("expiry ended the replay: %v", err)
	}
	if err := revocations.Replace([]string{claims.JTI}); err != nil {
		t.Fatal(err)
	}
	var refused *StreamError
	if _, err := stream.Next(t.Context()); !errors.As(err, &refused) || refused.Code != "credential_revoked" {
		t.Fatalf("a revoked replay kept streaming: %v", err)
	}
	authorizer.CloseAuthorization()
	if live := revocations.Live(); len(live) != 0 {
		t.Fatalf("the ended replay stayed in the live list: %v", live)
	}
}
