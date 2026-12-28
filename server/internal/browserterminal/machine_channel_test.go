package browserterminal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

type machineTestAuthorizer struct{ testBrowserAuthorizer }

func (a *machineTestAuthorizer) ResolveMachineChannel(_ context.Context, userID, machineID string) (Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if userID != a.decision.UserID || machineID != a.decision.MachineID {
		return Decision{}, ErrForbidden
	}
	return a.decision, nil
}

// The console's channel to a machine: the ticket names one machine, the edge admission mints a credential bound to the
// browser and its key with only the scopes the decision allows, and losing the Inbox closes the channel.
func TestEdgeAdmitsMachineChannelAndClosesItWhenAccessChanges(t *testing.T) {
	const origin = "https://dashboard.example.test"
	decision := Decision{WorkspaceID: "team_1", UserID: "usr_1", OwnerAccountID: "usr_owner", MachineID: "mch_1", Inbox: true, EnvironmentID: "env_1", HostWSSURL: "wss://machine.runtime.example.test/v1/browser-terminal", EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_1", Role: machinechannel.Role, PolicyGeneration: 1}
	authorizer := &machineTestAuthorizer{testBrowserAuthorizer{decision: decision}}
	tickets := &recordingTickets{}
	issuing := &Gateway{Tickets: tickets, Authorizer: authorizer, AllowedOrigins: []string{origin}}
	issued, _, _, err := issuing.IssueMachine(context.Background(), "usr_1", "browser_1", "mch_1", origin, testBrowserKeyDigest)
	if err != nil || issued.Role != machinechannel.Role || tickets.issued.MachineID != "mch_1" || tickets.issued.TerminalSessionID != "" {
		t.Fatalf("issue = %+v %+v %v", issued, tickets.issued, err)
	}
	for name, ask := range map[string][2]string{"another person": {"usr_2", "mch_1"}, "another machine": {"usr_1", "mch_2"}} {
		if _, _, _, err := issuing.IssueMachine(context.Background(), ask[0], "browser_1", ask[1], origin, testBrowserKeyDigest); err != ErrForbidden {
			t.Errorf("%s: %v", name, err)
		}
	}

	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ticket := Ticket{UserID: "usr_1", BrowserSessionID: "ses_1", MachineID: "mch_1", Origin: origin, Role: machinechannel.Role, PolicyGeneration: 1, BrowserPublicKeySHA256: testBrowserKeyDigest}
	counted := make(chan string, 1)
	gateway := &Gateway{AdmissionLifetime: time.Minute, Tickets: &edgeTestTickets{active: true, ticket: ticket, value: "machine-ticket"}, Authorizer: authorizer, Signer: signer, HoldsCarrier: holdsOnly("edge_1"), Issuer: "https://api.example.test", AllowedOrigins: []string{origin},
		RecordChannelUsage: func(_ context.Context, _, machine, _, actor string, _ time.Time) error {
			counted <- machine + " " + actor
			return nil
		}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gateway.ServeEdgeControl(w, r, "edge_1", "epoch_1") }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws://"+strings.TrimPrefix(server.URL, "http://"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	request, _ := json.Marshal(EdgeControlRequest{Ticket: "machine-ticket", Origin: origin, Host: "machine.runtime.example.test"})
	if err := connection.Write(ctx, websocket.MessageText, request); err != nil {
		t.Fatal(err)
	}
	_, payload, err := connection.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var admitted struct {
		Credential    string `json:"credential"`
		AttachmentID  string `json:"attachment_id"`
		Counted       bool   `json:"counted"`
		EnvironmentID string `json:"environment_id"`
	}
	if err := json.Unmarshal(payload, &admitted); err != nil || admitted.AttachmentID == "" || !admitted.Counted || admitted.EnvironmentID != "env_1" {
		t.Fatalf("admission %s: %v", payload, err)
	}
	if who := <-counted; who != "mch_1 usr_1" {
		t.Fatalf("downloads count for %q", who)
	}
	claims, err := signer.VerifyCredential(admitted.Credential, gateway.Issuer, machinechannel.CredentialClass, time.Now())
	if err != nil || claims.MachineID != "mch_1" || claims.AccountID != "usr_1" || claims.UserID != "usr_1" || claims.EnvironmentID != "env_1" || claims.SessionID != "" ||
		claims.BrowserAttachmentID != admitted.AttachmentID || claims.BrowserPublicKeySHA256 != testBrowserKeyDigest || !slices.Equal(claims.Scopes, machinechannel.Scopes(true)) {
		t.Fatalf("machine channel claims %#v: %v", claims, err)
	}
	authorizer.mu.Lock()
	authorizer.decision.Inbox = false
	authorizer.mu.Unlock()
	for {
		if _, data, err := connection.Read(ctx); err != nil {
			break
		} else if string(data) != "ok" {
			t.Fatalf("unexpected control message %q", data)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("a channel outlived its Inbox access")
	}
}

// An uncounted browser channel is admitted even when its network log write fails.
func TestEdgeAdmitsUncountedMachineChannelWhenFlowWriteFails(t *testing.T) {
	const origin = "https://dashboard.example.test"
	decision := Decision{WorkspaceID: "team_1", UserID: "usr_1", OwnerAccountID: "usr_owner", MachineID: "mch_1", Inbox: false, EnvironmentID: "env_1", HostWSSURL: "wss://machine.runtime.example.test/v1/browser-terminal", EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_1", Role: machinechannel.Role, PolicyGeneration: 1}
	authorizer := &machineTestAuthorizer{testBrowserAuthorizer{decision: decision}}
	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	flows := flowlog.New(nil, config.Default().Business)
	called := make(chan string, 1)
	ticket := Ticket{UserID: "usr_1", BrowserSessionID: "ses_1", MachineID: "mch_1", Origin: origin, Role: machinechannel.Role, PolicyGeneration: 1, BrowserPublicKeySHA256: testBrowserKeyDigest}
	gateway := &Gateway{AdmissionLifetime: time.Minute, Tickets: &edgeTestTickets{active: true, ticket: ticket, value: "flow-ticket"}, Authorizer: authorizer, Signer: signer, HoldsCarrier: holdsOnly("edge_1"), Issuer: "https://api.example.test", AllowedOrigins: []string{origin},
		RecordChannelFlow: func(ctx context.Context, _, machine, _, actor string, _ time.Time) {
			flows.Later(ctx, "http_terminal", func(context.Context) error {
				called <- machine + " " + actor
				return errors.New("flow write failed")
			})
		}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gateway.ServeEdgeControl(w, r, "edge_1", "epoch_1") }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws://"+strings.TrimPrefix(server.URL, "http://"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	request, _ := json.Marshal(EdgeControlRequest{Ticket: "flow-ticket", Origin: origin, Host: "machine.runtime.example.test"})
	if err := connection.Write(ctx, websocket.MessageText, request); err != nil {
		t.Fatal(err)
	}
	_, payload, err := connection.Read(ctx)
	if err != nil {
		t.Fatalf("admission failed on flow write error: %v", err)
	}
	var admitted struct {
		AttachmentID string `json:"attachment_id"`
		Counted      bool   `json:"counted"`
	}
	if err := json.Unmarshal(payload, &admitted); err != nil || admitted.AttachmentID == "" || admitted.Counted {
		t.Fatalf("admission %s: %v", payload, err)
	}
	flows.Wait()
	select {
	case who := <-called:
		if who != "mch_1 usr_1" {
			t.Fatalf("flow recorded for %q, want mch_1 usr_1", who)
		}
	default:
		t.Fatal("RecordChannelFlow did not run")
	}
}
