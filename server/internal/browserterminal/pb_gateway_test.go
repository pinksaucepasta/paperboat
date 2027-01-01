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
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

type pbTestTickets struct{ guestTestTickets }

func (s *pbTestTickets) CLISessionActive(context.Context, string, string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active, nil
}

type pbTestAuthorizer struct {
	testBrowserAuthorizer
	err error
}

func (a *pbTestAuthorizer) ResolveRole(context.Context, string, string) (Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.decision, a.err
}

// A terminal open in pb ends at the next live check once its person's sign-in, access or company sign-in ended.
func TestPBEdgeDisconnectsWhenAccessEnds(t *testing.T) {
	decision := guestTestDecision()
	decision.GuestSessionID, decision.UserID = "", "account_1"
	ticket := Ticket{UserID: "account_1", CLISessionID: "cli_1", TerminalSessionID: decision.TerminalSessionID, Origin: "https://dashboard.example.test", Role: "viewer", PolicyGeneration: 1, BrowserPublicKeySHA256: testBrowserKeyDigest}
	for name, end := range map[string]func(*pbTestTickets, *pbTestAuthorizer){
		"signed out of pb": func(s *pbTestTickets, _ *pbTestAuthorizer) { s.active = false },
		"removed":          func(_ *pbTestTickets, a *pbTestAuthorizer) { a.err = usermachines.ErrTerminalSessionNotFound },
		"company sign-in due": func(_ *pbTestTickets, a *pbTestAuthorizer) {
			a.err = teams.ErrSSORequired
		},
		"another role": func(_ *pbTestTickets, a *pbTestAuthorizer) { a.decision.Role = "interactive" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			signer, err := mint.NewEphemeral(time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			tickets := &pbTestTickets{guestTestTickets{edgeTestTickets: edgeTestTickets{active: true, ticket: ticket, value: "pb-ticket"}}}
			authorizer := &pbTestAuthorizer{testBrowserAuthorizer: testBrowserAuthorizer{decision: decision}}
			gateway := &Gateway{Tickets: tickets, Authorizer: authorizer, Signer: signer, HoldsCarrier: holdsOnly("edge_1"), Issuer: "https://api.example.test", AllowedOrigins: []string{ticket.Origin}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gateway.ServeEdgeControl(w, r, "edge_1", "epoch_1") }))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws://"+strings.TrimPrefix(server.URL, "http://"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			raw, _ := json.Marshal(EdgeControlRequest{Ticket: "pb-ticket", Origin: ticket.Origin, Host: "machine.runtime.example.test"})
			if err = conn.Write(ctx, websocket.MessageText, raw); err != nil {
				t.Fatal(err)
			}
			if _, raw, err = conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
			var admission struct {
				Credential string `json:"credential"`
			}
			if err = json.Unmarshal(raw, &admission); err != nil {
				t.Fatal(err)
			}
			claims, err := signer.VerifyCredential(admission.Credential, gateway.Issuer, "browser_terminal_operation", time.Now())
			if err != nil || len(claims.Scopes) != 1 || claims.Scopes[0] != "terminal:view" || claims.SessionID != ticket.TerminalSessionID || claims.BrowserPublicKeySHA256 != testBrowserKeyDigest {
				t.Fatalf("credential: %+v %v", claims, err)
			}
			tickets.mu.Lock()
			authorizer.mu.Lock()
			end(tickets, authorizer)
			authorizer.mu.Unlock()
			tickets.mu.Unlock()
			if _, _, err = conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("the open terminal went on: %v", err)
			}
		})
	}
}

func TestPBTicketsAreNotForTheOwner(t *testing.T) {
	authorizer := &guestTestAuthorizer{decision: guestTestDecision()}
	gateway := &Gateway{Authorizer: authorizer, Tickets: &pbTestTickets{}, AllowedOrigins: []string{"https://dashboard.example.test"}}
	issue := func() (Ticket, error) {
		ticket, _, _, err := gateway.IssueCLI(t.Context(), "account_1", "cli_1", "term_1", gateway.AllowedOrigins[0], testBrowserKeyDigest)
		return ticket, err
	}
	if ticket, err := issue(); err != nil || ticket.CLISessionID != "cli_1" || ticket.UserID != "account_1" || ticket.BrowserSessionID != "" || ticket.Role != "viewer" {
		t.Fatalf("pb's ticket: %+v %v", ticket, err)
	}
	authorizer.decision.Role = "owner"
	if _, err := issue(); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the owner's: %v", err)
	}
}
