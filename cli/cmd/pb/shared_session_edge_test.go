package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/spf13/cobra"
)

func TestASharedTerminalIsNamedByItsIDOrItsLink(t *testing.T) {
	for value, want := range map[string]string{
		"term_1": "term_1", " term_1 ": "term_1",
		"https://console.example.test/terminal/term_1":            "term_1",
		"https://console.example.test/terminals/term_1?join=code": "term_1",
		"https://console.example.test/machines/term_1":            "",
		"https://console.example.test/terminal/term_1/more":       "",
		"https://console.example.test":                            "",
		"":                                                        "",
	} {
		id, site, err := sharedTerminalID(value)
		if id != want || (err == nil) != (want != "") {
			t.Errorf("%q = %q, %v", value, id, err)
		}
		if want != "" && strings.Contains(value, "://") != (site == "https://console.example.test") {
			t.Errorf("%q is of the console %q", value, site)
		}
	}
}

// The account's own access decides the way in: a team's grant goes the direct way, an email's opens the terminal through
// the edge, and only what is not shared asks for a code, which leaves pb in the request's body alone.
func TestHowASharedTerminalIsJoined(t *testing.T) {
	const code = "ABCD-EFGH-JKLM"
	joins := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refuse := func(status int, code string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": code}})
		}
		if r.URL.Query().Has("workspace") || strings.Contains(r.URL.String(), code) || r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("asked %s", r.URL)
		}
		body, _ := io.ReadAll(r.Body)
		in := map[string]string{}
		_ = json.Unmarshal(body, &in)
		_, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/terminal-sessions/"), "/")
		switch {
		case strings.HasSuffix(r.URL.Path, "/client-configuration"):
			writeAPIData(t, w, map[string]any{"version": "1", "machines_url": "https://console.example.test/machines", "console_url": "https://console.example.test"})
		case r.URL.Path == "/v1/terminal-sessions/mailed/sharing":
			writeAPIData(t, w, map[string]any{"id": "mailed", "role": "viewer", "browser_only": true})
		case r.URL.Path == "/v1/terminal-sessions/direct/sharing":
			writeAPIData(t, w, map[string]any{"id": "direct", "role": "viewer", "owner_team_id": "acme", "sharing": map[string]any{"team_id": "acme"}})
		case r.URL.Path == "/v1/terminal-sessions/due/sharing":
			refuse(http.StatusForbidden, "team_sso_required")
		case action == "sharing":
			refuse(http.StatusNotFound, "terminal_session_not_found")
		case action == "code-join" && in["code"] == code && len(in) == 1:
			joins++
			writeAPIData(t, w, map[string]any{"access_method": "code", "guest_token": "guest-secret"})
		case action == "code-join":
			refuse(http.StatusNotFound, "terminal_code_unavailable")
		case r.URL.Path == "/v1/terminal-sessions/mailed/browser-ticket" && in["browser_public_key_sha256"] == "key" && len(in) == 1,
			r.URL.Path == "/v1/terminal-sessions/other/guest-browser-ticket" && in["browser_public_key_sha256"] == "key" && in["guest_token"] == "guest-secret":
			writeAPIData(t, w, map[string]any{"role": "viewer"})
		default:
			t.Errorf("asked %s %s", r.Method, r.URL)
			refuse(http.StatusNotFound, "not_found")
		}
	}))
	defer backend.Close()
	client := api.New(backend.URL, config.Credential{AccessToken: "token"}, backend.Client())
	if err := client.SetWorkspace("personal"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, id, site, input string
		edge                  bool
		workspace             string // of the direct way
		refusal               string
	}{
		{name: "by email", id: "mailed", edge: true},
		{name: "by email, with its link", id: "mailed", site: "https://console.example.test", edge: true},
		{name: "with a team", id: "direct", workspace: "acme"},
		{name: "company sign-in due", id: "due"},
		{name: "by code", id: "other", input: " " + code + " \nls\n", edge: true},
		{name: "a wrong code", id: "other", input: "WRONG\n", refusal: "terminal_code_unavailable"},
		{name: "no code", id: "other", refusal: "join with a code"},
		{name: "another server's link", id: "other", site: "https://elsewhere.example.test", input: code + "\n", refusal: "another Paperboat server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var said bytes.Buffer
			input := strings.NewReader(tc.input)
			command := &cobra.Command{}
			command.SetContext(t.Context())
			command.SetIn(input)
			command.SetErr(&said)
			joiner, workspace, err := edgeJoiner(command, client, tc.id, tc.site)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error()+apiErrorCode(err), tc.refusal) || strings.Contains(err.Error(), code) {
					t.Fatalf("refused with %v", err)
				}
				return
			}
			if err != nil || (joiner != nil) != tc.edge || workspace != tc.workspace {
				t.Fatalf("joiner = %v in %q, %v", joiner, workspace, err)
			}
			if strings.Contains(said.String(), code) {
				t.Fatal("the code was printed")
			}
			if joiner == nil {
				return
			}
			if joiner.SessionID != tc.id || joiner.Origin != "https://console.example.test" {
				t.Fatalf("joins %s from %s", joiner.SessionID, joiner.Origin)
			}
			if ticket, err := joiner.Ticket(t.Context(), "key"); err != nil || ticket.Role != "viewer" {
				t.Fatalf("ticket = %+v, %v", ticket, err)
			}
			if rest, _ := io.ReadAll(input); tc.input != "" && string(rest) != "ls\n" {
				t.Fatalf("what follows the code is typed in the terminal, got %q", rest)
			}
		})
	}
	if joins != 1 {
		t.Fatalf("%d joins with a code", joins)
	}
}

// A terminal shared by email is in no workspace, so the lists ask without one and keep what is not listed yet.
func TestTerminalsSharedByEmailAreListed(t *testing.T) {
	failing := false
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var items []any
		switch {
		case failing && !r.URL.Query().Has("workspace") && r.URL.Path != "/v1/workspaces":
			w.WriteHeader(http.StatusForbidden)
			return
		case r.URL.Path == "/v1/workspaces":
			writeTestWorkspaces(t, w, "personal")
			return
		case r.URL.Query().Get("workspace") == "personal":
			items = []any{map[string]any{"id": "team_link", "browser_only": true}, map[string]any{"id": "granted"}}
		case r.URL.Query().Get("owner") == "shared":
			items = []any{map[string]any{"id": "team_link", "browser_only": true}, map[string]any{"id": "granted"}, map[string]any{"id": "mailed", "browser_only": true}, map[string]any{"id": "in_a_team"}}
		default:
			t.Errorf("asked %s", r.URL)
		}
		writeAPIData(t, w, map[string]any{"items": items, "pagination": map[string]any{"limit": echoedLimit(r), "offset": 0, "total": len(items), "next_offset": nil}})
	}))
	defer backend.Close()
	client := api.New(backend.URL, config.Credential{AccessToken: "token"}, backend.Client())
	sessions, total, err := sharedSessionsEverywhere(t.Context(), io.Discard, client, url.Values{}, 0)
	if err != nil || total != 3 || len(sessions) != 3 || sessions[2].ID != "mailed" {
		t.Fatalf("%d of %d: %+v, %v", len(sessions), total, sessions, err)
	}
	failing = true
	var warned bytes.Buffer
	sessions, _, err = sharedSessionsEverywhere(t.Context(), &warned, client, url.Values{}, 0)
	if err != nil || len(sessions) != 2 || strings.TrimSpace(warned.String()) != sharedByEmailMissing {
		t.Fatalf("without the list by email: %+v, %v, %q", sessions, err, warned.String())
	}
}

// A script that sends no code yet, on an input that stays open, reads what pb waits for.
func TestTheCodeIsAskedForOnStandardError(t *testing.T) {
	input, typing := io.Pipe()
	said, saying := io.Pipe()
	command := &cobra.Command{}
	command.SetContext(t.Context())
	command.SetIn(input)
	command.SetErr(saying)
	code := make(chan string, 1)
	go func() {
		got, _ := joinCode(command)
		code <- got
	}()
	line, err := bufio.NewReader(said).ReadString('\n')
	if err != nil || line != "This terminal has ended or isn't shared with your account. If you have a join code, enter it.\n" {
		t.Fatalf("asked %q, %v", line, err)
	}
	if _, err := io.WriteString(typing, "ABCD\n"); err != nil {
		t.Fatal(err)
	}
	if got := <-code; got != "ABCD" {
		t.Fatalf("code = %q", got)
	}
}

func TestARefusedRedialEndsTheTerminal(t *testing.T) {
	attempts := func(err error) int {
		n := 0
		first := &endedConn{}
		conn := tunnel.NewReconnectingConn(t.Context(), first, 3, 0, func(ctx context.Context) (tunnel.Conn, error) {
			n++
			return nil, edgeRedialError(err)
		})
		_, _ = conn.Wait()
		return n
	}
	for name, err := range map[string]error{
		"signed out": config.ErrNoCredentials, "sign-in refused": &api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"},
		"removed": &api.APIError{Status: http.StatusNotFound, Code: "terminal_session_not_found"}, "a new code": &api.APIError{Status: http.StatusNotFound, Code: "terminal_code_unavailable"},
		"company sign-in due": &api.APIError{Status: http.StatusForbidden, Code: "team_sso_required"},
	} {
		if n := attempts(err); n != 1 {
			t.Errorf("%s: asked %d times", name, n)
		}
	}
	if n := attempts(errors.New("no network")); n < 2 {
		t.Errorf("no network: asked %d times, want again", n)
	}
}

// Whatever ends a joined terminal is printed in its own words and is no fault of pb.
func TestWhatEndsAJoinedTerminalIsPrintedAsWritten(t *testing.T) {
	refused := func(status int, code string) error {
		return edgeRedialError(&api.APIError{Status: status, Code: code})
	}
	for want, end := range map[string]error{
		"The shared terminal has closed.": browserterminal.Refusal("The shared terminal has closed."),
		"access ended: this terminal has closed or is no longer shared with you. Ask its owner.":           refused(http.StatusNotFound, "terminal_session_not_found"),
		"Your company sign-in for a team has run out. Run `pb switch` to see which one and sign in again.": refused(http.StatusForbidden, api.TeamSSORequiredCode),
		"pb is signed out. Run pb login and join again.":                                                   edgeRedialError(config.ErrNoCredentials),
	} {
		conn := tunnel.NewReconnectingConn(t.Context(), &endedConn{}, 3, 0, func(context.Context) (tunnel.Conn, error) { return nil, tunnel.StopReconnect(end) })
		_, err := conn.Wait()
		err = joinedTerminalEnd(err)
		failure := classifyCommandFailure(err)
		if got := commandFailureMessage(err, failure); got != want || failure.kind == commandUnexpected {
			t.Errorf("printed %q (kind %d), want %q", got, failure.kind, want)
		}
	}
}

// endedConn is a connection that was lost.
type endedConn struct{ tunnel.Conn }

func (endedConn) Read([]byte) (int, error) { return 0, io.EOF }
func (endedConn) Wait() (int, error)       { return 1, tunnel.ErrTransportLost }
func (endedConn) Close() error             { return nil }
