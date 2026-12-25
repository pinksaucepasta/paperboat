package browserterminal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

const (
	testRecordingID = "rec_01234567-89ab-cdef-0123-456789abcdef"
	testShareID     = "rsh_AAAAAAAAAAAAAAAAAAAAAA"
)

type recordingTestAuthorizer struct {
	testBrowserAuthorizer
}

func (a *recordingTestAuthorizer) ResolveRecording(_ context.Context, userID, recordingID string) (Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if userID != a.decision.UserID || recordingID != a.decision.RecordingID {
		return Decision{}, ErrForbidden
	}
	return a.decision, nil
}

func (a *recordingTestAuthorizer) ResolveRecordingShare(_ context.Context, _, shareID string) (Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if shareID != testShareID || a.decision.RecordingID == "" {
		return Decision{}, ErrForbidden
	}
	return a.decision, nil
}

func recordingDecision() Decision {
	return Decision{WorkspaceID: "team_1", UserID: "usr_1", OwnerAccountID: "usr_1", RecordingID: testRecordingID, MachineID: "mch_1", EnvironmentID: "env_1", HostWSSURL: "wss://machine.runtime.example.test/v1/browser-terminal", EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_1", Role: RoleRecording, PolicyGeneration: 1}
}

// A recording replay channel: the ticket names one recording, the edge admission mints a recording_replay
// credential bound to the browser attachment and key, and losing replay permission closes the channel.
func TestEdgeAdmitsRecordingReplayChannelAndClosesItWhenAccessEnds(t *testing.T) {
	tickets := &recordingTickets{}
	authorizer := &recordingTestAuthorizer{testBrowserAuthorizer{decision: recordingDecision()}}
	issuing := &Gateway{Tickets: tickets, Authorizer: authorizer, AllowedOrigins: []string{"https://dashboard.example.test"}}
	issued, streamURL, _, err := issuing.IssueRecording(context.Background(), "usr_1", "browser_1", testRecordingID, "https://dashboard.example.test", testBrowserKeyDigest)
	if err != nil || issued.Role != RoleRecording || streamURL != "wss://machine.runtime.example.test/v1/browser-terminal" {
		t.Fatalf("issue = %+v %q %v", issued, streamURL, err)
	}
	if got := tickets.issued; got.RecordingID != testRecordingID || got.TerminalSessionID != "" || got.InspectorCredentialID != "" {
		t.Fatalf("stored ticket bindings = %#v", got)
	}
	plain := &Gateway{Tickets: tickets, Authorizer: &testBrowserAuthorizer{decision: recordingDecision()}, AllowedOrigins: []string{"https://dashboard.example.test"}}
	if _, _, _, err := plain.IssueRecording(context.Background(), "usr_1", "browser_1", testRecordingID, "https://dashboard.example.test", testBrowserKeyDigest); err != ErrForbidden {
		t.Fatalf("terminal authorizer admitted a recording ticket: %v", err)
	}

	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ticket := Ticket{UserID: "usr_1", BrowserSessionID: "ses_1", RecordingID: testRecordingID, Origin: "https://dashboard.example.test", Role: RoleRecording, PolicyGeneration: 1, BrowserPublicKeySHA256: testBrowserKeyDigest}
	gateway := &Gateway{Tickets: &edgeTestTickets{active: true, ticket: ticket, value: "recording-ticket"}, Authorizer: authorizer, Signer: signer, HoldsCarrier: holdsOnly("edge_1"), Issuer: "https://api.example.test", AllowedOrigins: []string{ticket.Origin}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.ServeEdgeControl(w, r, "edge_1", "epoch_1")
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws://"+strings.TrimPrefix(server.URL, "http://"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	request, _ := json.Marshal(EdgeControlRequest{Ticket: "recording-ticket", Origin: ticket.Origin, Host: "machine.runtime.example.test"})
	if err := connection.Write(ctx, websocket.MessageText, request); err != nil {
		t.Fatal(err)
	}
	_, payload, err := connection.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var admitted struct {
		Credential   string `json:"credential"`
		AttachmentID string `json:"attachment_id"`
	}
	if err := json.Unmarshal(payload, &admitted); err != nil || admitted.AttachmentID == "" {
		t.Fatalf("admission %s: %v", payload, err)
	}
	claims, err := signer.VerifyCredential(admitted.Credential, gateway.Issuer, recording.CredentialClass, time.Now())
	if err != nil || claims.MachineID != "mch_1" || claims.AccountID != "usr_1" || claims.WorkspaceID != "team_1" || claims.EnvironmentID != "env_1" ||
		claims.ResourceKind != recording.ResourceKind || claims.ResourceID != testRecordingID || claims.CLIClientSessionID != "" ||
		claims.BrowserAttachmentID != admitted.AttachmentID || claims.BrowserPublicKeySHA256 != testBrowserKeyDigest || claims.Scopes[0] != recording.Scope {
		t.Fatalf("recording credential claims %#v: %v", claims, err)
	}
	authorizer.mu.Lock()
	authorizer.decision.RecordingID = "rec_ffffffff-89ab-cdef-0123-456789abcdef" // replay permission gone
	authorizer.mu.Unlock()
	for {
		if _, data, err := connection.Read(ctx); err != nil {
			break
		} else if string(data) != "ok" {
			t.Fatalf("unexpected control message %q", data)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("revoked recording channel stayed open")
	}
}

// A shared recording's visitor nobody signed in as: the ticket is bound to the share, the machine's credential opens the
// one recording and names the share instead of an account, the bytes count toward the machine's workspace, the share
// has a bounded number of readers, and stopping it closes the page's channel.
func TestEdgeAdmitsASharedRecordingsVisitor(t *testing.T) {
	const origin = "https://dashboard.example.test"
	tickets := &recordingTickets{}
	authorizer := &recordingTestAuthorizer{testBrowserAuthorizer{decision: recordingDecision()}}
	issuing := &Gateway{Tickets: tickets, Authorizer: authorizer, AllowedOrigins: []string{origin}}
	issue := func(user, session, share string) error {
		_, _, _, err := issuing.IssueRecordingShare(context.Background(), user, session, share, testRecordingID, origin, testBrowserKeyDigest)
		return err
	}
	if err := issue("", "", testShareID); err != nil {
		t.Fatal(err)
	}
	if got := tickets.issued; got.RecordingShareID != testShareID || got.RecordingID != testRecordingID || got.UserID != "" || got.BrowserSessionID != "" {
		t.Fatalf("stored ticket bindings = %#v", got)
	}
	if err := issue("usr_2", "ses_2", testShareID); err != nil || tickets.issued.UserID != "usr_2" {
		t.Fatalf("a signed-in visitor = %#v, %v", tickets.issued, err)
	}
	if err := issue("usr_2", "", testShareID); err != ErrForbidden {
		t.Fatalf("an account without its browser session = %v", err)
	}
	if err := issue("", "", "rsh_BBBBBBBBBBBBBBBBBBBBBB"); err != ErrForbidden {
		t.Fatalf("another share = %v", err)
	}

	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ticket := Ticket{RecordingShareID: testShareID, RecordingID: testRecordingID, Origin: origin, Role: RoleRecording, PolicyGeneration: 1, BrowserPublicKeySHA256: testBrowserKeyDigest}
	counted := make(chan string, 1)
	// The account session check answers inactive: a visitor without an account must not need one.
	gateway := &Gateway{Tickets: &edgeTestTickets{ticket: ticket, value: "share-ticket"}, Authorizer: authorizer, Signer: signer, HoldsCarrier: holdsOnly("edge_1"), Issuer: "https://api.example.test", AllowedOrigins: []string{origin},
		RecordChannelUsage: func(_ context.Context, _, machine, _, _ string, _ time.Time) error { counted <- machine; return nil }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.ServeEdgeControl(w, r, "edge_1", "epoch_1")
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws://"+strings.TrimPrefix(server.URL, "http://"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	request, _ := json.Marshal(EdgeControlRequest{Ticket: "share-ticket", Origin: origin, Host: "machine.runtime.example.test"})
	if err := connection.Write(ctx, websocket.MessageText, request); err != nil {
		t.Fatal(err)
	}
	_, payload, err := connection.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var admitted struct {
		Credential string `json:"credential"`
		Counted    bool   `json:"counted"`
	}
	if err := json.Unmarshal(payload, &admitted); err != nil || !admitted.Counted {
		t.Fatalf("admission %s: %v", payload, err)
	}
	if machine := <-counted; machine != "mch_1" {
		t.Fatalf("traffic counts for %q", machine)
	}
	claims, err := signer.VerifyCredential(admitted.Credential, gateway.Issuer, recording.CredentialClass, time.Now())
	if err != nil || claims.ResourceKind != recording.ResourceKind || claims.ResourceID != testRecordingID || claims.AccountID != testShareID || claims.MachineID != "mch_1" || claims.BrowserPublicKeySHA256 != testBrowserKeyDigest {
		t.Fatalf("credential claims %#v: %v", claims, err)
	}
	for range maxShareReaders - 1 {
		if _, ok := gateway.hold(ticket); !ok {
			t.Fatal("the share's reader limit is lower than it says")
		}
	}
	if _, ok := gateway.hold(ticket); ok {
		t.Fatal("a share has no limit of readers")
	}
	signedIn := ticket
	signedIn.UserID, signedIn.BrowserSessionID = "usr_2", "ses_2"
	if _, ok := gateway.hold(signedIn); ok || gateway.active["ses_2"] != 0 {
		t.Fatal("a signed-in visitor passed the share's limit, or kept a place after the refusal")
	}
	authorizer.mu.Lock()
	authorizer.decision.RecordingID = "" // stopped
	authorizer.mu.Unlock()
	for {
		if _, data, err := connection.Read(ctx); err != nil {
			break
		} else if string(data) != "ok" {
			t.Fatalf("unexpected control message %q", data)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("a stopped share's channel stayed open")
	}
}

type refusingReplays struct{ err error }

func (r refusingReplays) ResolveReplay(context.Context, string, string) (string, string, string, error) {
	return "", "", "", r.err
}

func (r refusingReplays) ResolveShare(context.Context, string, string) (string, string, string, string, error) {
	return "", "", "", "", r.err
}

// The recordings service refuses with its own errors. An open replay channel must see them as an answered refusal
// (closed at the next check, reason revoked), not as an outage the edge waits six seconds out.
func TestRemovedReplayPermissionIsAnAnsweredRefusal(t *testing.T) {
	for _, refusal := range []error{recordings.ErrForbidden, recordings.ErrNotFound, recordings.ErrDeleted, recordings.ErrNeedsTeam} {
		_, err := MachineAuthorizer{Recordings: refusingReplays{refusal}}.ResolveRecording(context.Background(), "usr_1", testRecordingID)
		if !expectedTerminalRejection(err) {
			t.Errorf("%v became %v, which the edge treats as an outage", refusal, err)
		}
	}
	for _, refusal := range []error{recordings.ErrShareEnded, recordings.ErrShareSignIn, recordings.ErrShareNotAllowed, teams.ErrSSORequired} {
		_, err := MachineAuthorizer{Recordings: refusingReplays{refusal}}.ResolveRecordingShare(context.Background(), "", testShareID)
		if !expectedTerminalRejection(err) {
			t.Errorf("%v became %v, which the edge treats as an outage", refusal, err)
		}
	}
	_, err := MachineAuthorizer{Recordings: refusingReplays{errors.New("database unavailable")}}.ResolveRecording(context.Background(), "usr_1", testRecordingID)
	if err == nil || expectedTerminalRejection(err) {
		t.Fatalf("an outage was taken as a refusal: %v", err)
	}
}
