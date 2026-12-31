package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

func TestTerminalCodeBrowserAuthorizationPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	writer := audit.NewWriter(store)
	accounts := auth.NewService(store, writer, testauth.FakeSignInVerifier{}, []string{"terminal-code-session"}, true, "https://login.example.test")
	machines := usermachines.New(store, writer, usermachines.Policy{}, nil)
	machines.ConfigureInstallationEncryption("test-encryption-key")
	gateway := &browserterminal.Gateway{Tickets: browserterminal.TicketStore{DB: store}, Authorizer: browserterminal.MachineAuthorizer{Service: machines}, AllowedOrigins: []string{"https://login.example.test"}}
	router := NewRouter(Options{Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: accounts, DeviceAuth: auth.NewDeviceService(store, writer, config.Default().CLIAuth, []string{"terminal-code-machine"}), Machines: machines, BrowserTerminal: gateway})
	suffix := fmt.Sprint(time.Now().UnixNano())
	ownerEmail := "code-http-owner-" + suffix + "@example.test"
	otherEmail := "code-http-other-" + suffix + "@example.test"
	ownerCookies := loginCookies(t, authTestOriginHandler{next: router}, "workos_code_http_owner_"+suffix+":"+ownerEmail+":Code Owner")
	otherCookies := loginCookies(t, authTestOriginHandler{next: router}, "workos_code_http_other_"+suffix+":"+otherEmail+":Other")
	var ownerID string
	if err = store.SQL().QueryRowContext(ctx, `SELECT id FROM users WHERE primary_email=$1`, ownerEmail).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	machine, terminal, second := "mch_code_http_"+suffix, "term_code_http_"+suffix, "term_code_http_second_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(ctx, `DELETE FROM user_machine_terminal_sessions WHERE id IN ($1,$2)`, terminal, second)
		store.SQL().ExecContext(ctx, `DELETE FROM user_machines WHERE id=$1`, machine)
		store.SQL().ExecContext(ctx, `DELETE FROM users WHERE primary_email IN ($1,$2)`, ownerEmail, otherEmail)
	})
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,'code-api-host','linux','amd64','/workspace','online','occupied')`, machine, ownerID, "env_code_http_"+suffix)
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,owner_account,desired_state,runtime_state) VALUES($1,$2,'test',$3,'open','running'),($4,$2,'second',$3,'open','running')`, terminal, machine, ownerID, second)
	call := func(method, path string, body any, cookies []*http.Cookie, origin, csrf string) *httptest.ResponseRecorder {
		t.Helper()
		encoded, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if csrf != "" {
			req.Header.Set(auth.CSRFHeaderName, csrf)
		}
		addCookies(req, cookies)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	path := "/v1/terminal-sessions/" + terminal
	check := func(rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("status %d want %d: %s", rec.Code, status, rec.Body.String())
		}
	}
	decode := func(rec *httptest.ResponseRecorder, target any) {
		t.Helper()
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(envelope.Data, target); err != nil {
			t.Fatal(err)
		}
	}
	enable := map[string]any{"expected_generation": 0, "enabled": true, "role": "viewer", "expires_in_seconds": 3600, "reset": false, "confirm_interactive_access": false}
	check(call("PUT", path+"/code-access", enable, nil, "https://login.example.test", ""), 401)
	check(call("PUT", path+"/code-access", enable, ownerCookies, "https://login.example.test", ""), 403)
	check(call("PUT", path+"/code-access", enable, otherCookies, "https://login.example.test", csrfCookie(t, otherCookies)), 404)
	activated := call("PUT", path+"/code-access", enable, ownerCookies, "https://login.example.test", csrfCookie(t, ownerCookies))
	check(activated, 200)
	var state usermachines.TerminalCodeAccess
	decode(activated, &state)
	if state.Code == "" || !state.Enabled {
		t.Fatal("activation lacked code")
	}
	check(call("GET", path+"/browser-session", nil, nil, "", ""), 404)
	owner := call("GET", path+"/browser-session", nil, ownerCookies, "", "")
	check(owner, 200)
	if !strings.Contains(owner.Body.String(), `"access_method":"account"`) {
		t.Fatal("owner did not take account branch")
	}
	check(call("GET", path+"/browser-session", nil, otherCookies, "", ""), 404)
	joinBody := map[string]string{"code": state.Code, "display_name": "Guest"}
	check(call("POST", path+"/code-join", joinBody, nil, "", ""), 403)
	check(call("POST", path+"/code-join", joinBody, nil, "https://other.test", ""), 403)
	// Reproduce the terminal closing between admission commit and metadata
	// lookup. The failed response must release its undelivered guest grant.
	functionName, triggerName := "code_http_close_"+suffix, "code_http_close_trigger_"+suffix
	exec(fmt.Sprintf(`CREATE FUNCTION paperboat.%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
      UPDATE paperboat.user_machine_terminal_sessions SET desired_state='closed',runtime_state='closed' WHERE id=NEW.terminal_session_id;
      RETURN NEW;
    END $$`, functionName))
	defer store.SQL().ExecContext(context.Background(), "DROP FUNCTION IF EXISTS paperboat."+functionName+"() CASCADE")
	exec(fmt.Sprintf(`CREATE TRIGGER %s AFTER INSERT ON paperboat.terminal_guest_sessions
      FOR EACH ROW WHEN (NEW.terminal_session_id='%s') EXECUTE FUNCTION paperboat.%s()`, triggerName, terminal, functionName))
	failedJoin := call("POST", path+"/code-join", joinBody, nil, "https://login.example.test", "")
	check(failedJoin, 404)
	if len(failedJoin.Result().Cookies()) != 0 {
		t.Fatal("failed join transferred a guest grant")
	}
	var abandoned int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM terminal_guest_sessions WHERE terminal_session_id=$1`, terminal).Scan(&abandoned); err != nil {
		t.Fatal(err)
	}
	if abandoned != 0 {
		t.Fatalf("failed metadata lookup abandoned %d guest sessions", abandoned)
	}
	exec("DROP TRIGGER " + triggerName + " ON paperboat.terminal_guest_sessions")
	exec("DROP FUNCTION paperboat." + functionName + "()")
	exec(`UPDATE user_machine_terminal_sessions SET desired_state='open',runtime_state='running' WHERE id=$1`, terminal)
	joined := call("POST", path+"/code-join", joinBody, nil, "https://login.example.test", "")
	check(joined, 200)
	cookies := joined.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("guest cookies %d", len(cookies))
	}
	cookie := cookies[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Fatal("guest cookie missing protected attributes")
	}
	// Shared with a team whose SSO sign-in is due, the link leads to that sign-in; a guest's code goes on working.
	team := "code-http-team-" + suffix
	t.Cleanup(func() {
		store.SQL().ExecContext(ctx, `DELETE FROM billing_workspaces WHERE team_id=$1`, team)
		store.SQL().ExecContext(ctx, `DELETE FROM teams WHERE team_id=$1`, team)
	})
	exec(`INSERT INTO teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, ownerID)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) SELECT $1,id,1,'member',true FROM users WHERE primary_email IN ($2,$3)`, team, ownerEmail, otherEmail)
	exec(`INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`UPDATE terminal_browser_access_policies SET audience='team',team_id=$2 WHERE terminal_session_id=$1`, terminal, team)
	due := call("GET", path+"/browser-session", nil, otherCookies, "", "")
	check(due, 403)
	if !strings.Contains(due.Body.String(), `"team_sso_required"`) {
		t.Fatalf("SSO due: %s", due.Body.String())
	}
	asGuest := call("GET", path+"/browser-session", nil, append(slices.Clone(otherCookies), cookie), "", "")
	check(asGuest, 200)
	if !strings.Contains(asGuest.Body.String(), `"access_method":"code"`) {
		t.Fatalf("a guest whose SSO is due: %s", asGuest.Body.String())
	}
	exec(`UPDATE terminal_browser_access_policies SET audience='owner',team_id=NULL WHERE terminal_session_id=$1`, terminal)
	// A cancelled request does not own the cleanup deadline, and cleanup is
	// exact-resource scoped: it cannot discard a guest from another terminal.
	abandonedGuest, err := machines.JoinTerminalWithCode(ctx, terminal, state.Code, "Cancelled join", "")
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancelRequest := context.WithCancel(ctx)
	cancelRequest()
	cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(cancelled), 2*time.Second)
	defer cancelCleanup()
	if err = machines.DiscardTerminalGuest(cleanupCtx, second, abandonedGuest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = machines.AuthenticateTerminalGuest(ctx, terminal, abandonedGuest.Token); err != nil {
		t.Fatalf("wrong-terminal cleanup removed guest: %v", err)
	}
	if err = machines.DiscardTerminalGuest(cleanupCtx, terminal, abandonedGuest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = machines.AuthenticateTerminalGuest(ctx, terminal, abandonedGuest.Token); err != usermachines.ErrTerminalCodeInvalid {
		t.Fatalf("cancelled admission not discarded: %v", err)
	}
	check(call("GET", path+"/browser-session", nil, cookies, "", ""), 200)
	check(call("GET", "/v1/me", nil, cookies, "", ""), 401)
	check(call("GET", "/v1/terminal-sessions", nil, cookies, "", ""), 401)
	check(call("GET", "/v1/terminal-sessions/"+second+"/browser-session", nil, cookies, "", ""), 404)
	check(call("GET", path+"/browser-session", nil, append(append([]*http.Cookie{}, cookies...), cookies...), "", ""), 404)
	// Signed-in users without an account grant can enter via the separate code grant.
	joinedOther := call("POST", path+"/code-join", joinBody, otherCookies, "https://login.example.test", "")
	check(joinedOther, 200)
	combined := append(append([]*http.Cookie{}, otherCookies...), joinedOther.Result().Cookies()...)
	allowedByCode := call("GET", path+"/browser-session", nil, combined, "", "")
	check(allowedByCode, 200)
	if !strings.Contains(allowedByCode.Body.String(), `"access_method":"code"`) {
		t.Fatal("unlisted account did not use guest branch")
	}
	// The account gives its name and the mark, whatever was typed; the rights stay the code's and the cookie a guest's.
	body := joinedOther.Body.String()
	if strings.Contains(joined.Body.String(), "signed_in") || strings.Count(body, `"signed_in":true`) != 1 || !strings.Contains(body, `"kind":"guest","display_name":"Other","signed_in":true`) || !strings.Contains(body, `"role":"viewer"`) || strings.Contains(body, "@example.test") {
		t.Fatalf("signed-in guest: %s", body)
	}
	check(call("GET", "/v1/me", nil, joinedOther.Result().Cookies(), "", ""), 401)
	check(call("GET", "/v1/terminal-sessions", nil, joinedOther.Result().Cookies(), "", ""), 401)
	// An address is no name: they keep the one they typed, without the mark.
	exec(`UPDATE users SET display_name=primary_email WHERE primary_email=$1`, otherEmail)
	joinedAddress := call("POST", path+"/code-join", map[string]string{"code": state.Code, "display_name": "Typed"}, otherCookies, "https://login.example.test", "")
	check(joinedAddress, 200)
	if body = joinedAddress.Body.String(); !strings.Contains(body, `"kind":"guest","display_name":"Typed"}`) || strings.Contains(body, "@example.test") {
		t.Fatalf("guest named by an address: %s", body)
	}
	ticketBody := map[string]string{"browser_public_key_sha256": strings.Repeat("A", 43)}
	check(call("POST", path+"/browser-ticket", ticketBody, cookies, "https://login.example.test", ""), 401)
	check(call("POST", path+"/guest-browser-ticket", ticketBody, cookies, "https://other.test", ""), 403)
	check(call("POST", path+"/guest-browser-ticket", ticketBody, nil, "https://login.example.test", ""), 404)
	// The owner's change ends the open connection at once, not at the gateway's next look two seconds later.
	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	gateway.Authorizer, gateway.Signer, gateway.Issuer = routedAuthorizer{browserterminal.MachineAuthorizer{Service: machines}}, signer, "https://api.example.test"
	gateway.HoldsCarrier = func(context.Context, browserterminal.Decision, string, string) (bool, error) { return true, nil }
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gateway.ServeEdgeControl(w, r, "edge_1", "epoch_1") }))
	defer edge.Close()
	var guestID string
	if err = store.SQL().QueryRowContext(ctx, `SELECT id FROM terminal_guest_sessions WHERE terminal_session_id=$1 AND display_name='Typed'`, terminal).Scan(&guestID); err != nil {
		t.Fatal(err)
	}
	endsAtOnce := func(what string, change func() *httptest.ResponseRecorder) {
		t.Helper()
		var role string
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(role,'viewer') FROM terminal_guest_sessions WHERE id=$1`, guestID).Scan(&role); err != nil {
			t.Fatal(err)
		}
		ticket, err := gateway.Tickets.Issue(ctx, browserterminal.Ticket{GuestSessionID: guestID, TerminalSessionID: terminal, Origin: "https://login.example.test", Role: role, PolicyGeneration: int64(state.Generation), BrowserPublicKeySHA256: strings.Repeat("A", 43)})
		if err != nil {
			t.Fatal(err)
		}
		dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(dialCtx, "ws://"+strings.TrimPrefix(edge.URL, "http://"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		raw, _ := json.Marshal(browserterminal.EdgeControlRequest{Ticket: ticket.Value, Origin: ticket.Origin, Host: "machine.runtime.example.test"})
		if err := conn.Write(dialCtx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		if _, raw, err = conn.Read(dialCtx); err != nil || !strings.Contains(string(raw), "credential") {
			t.Fatalf("%s: admission %s %v", what, raw, err)
		}
		check(change(), 200)
		changed := time.Now()
		for err == nil {
			_, _, err = conn.Read(dialCtx)
		}
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation || time.Since(changed) > time.Second {
			t.Fatalf("%s: the connection ended after %s with %v", what, time.Since(changed), err)
		}
	}
	setRole := func(role string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return call("PUT", path+"/participants/"+guestID+"/role", map[string]any{"role": role, "confirm_interactive_access": role == "interactive"}, ownerCookies, "https://login.example.test", csrfCookie(t, ownerCookies))
		}
	}
	endsAtOnce("raised", setRole("interactive"))
	endsAtOnce("lowered", setRole("viewer"))
	endsAtOnce("removed", func() *httptest.ResponseRecorder {
		return call("POST", path+"/participants/"+guestID+"/remove", map[string]any{"operation_id": "op_" + suffix, "expected_generation": 0}, ownerCookies, "https://login.example.test", csrfCookie(t, ownerCookies))
	})
	check(call("POST", path+"/code-join", joinBody, nil, "https://login.example.test", ""), 404)
	check(call("GET", path+"/browser-session", nil, cookies, "", ""), 200)
	stop := map[string]any{"expected_generation": state.Generation, "enabled": false, "role": "viewer", "expires_in_seconds": 3600, "reset": false, "confirm_interactive_access": false}
	check(call("PUT", path+"/code-access", stop, ownerCookies, "https://login.example.test", csrfCookie(t, ownerCookies)), 200)
	check(call("GET", path+"/browser-session", nil, cookies, "", ""), 404)
	check(call("POST", path+"/guest-browser-ticket", ticketBody, cookies, "https://login.example.test", ""), 404)
	check(call("POST", path+"/code-join", joinBody, nil, "https://login.example.test", ""), 404)
	check(call("GET", path+"/browser-session", nil, ownerCookies, "", ""), 200)
}

// routedAuthorizer decides as the server does and stands in for the machine: its route and its terminal process.
type routedAuthorizer struct {
	browserterminal.MachineAuthorizer
}

func (a routedAuthorizer) ResolveGuestRole(ctx context.Context, guest, terminal string) (browserterminal.Decision, error) {
	decision, err := a.MachineAuthorizer.ResolveGuestRole(ctx, guest, terminal)
	decision.HostWSSURL = "wss://machine.runtime.example.test/v1/browser-terminal"
	return decision, err
}

func (routedAuthorizer) SnapshotProcess(context.Context, browserterminal.Decision) (int64, error) {
	return 1, nil
}

func TestTerminalBrowserTicketKeepsPureRejectionsAndReportsMixedFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		status int
	}{
		{"invalid key", browserterminal.ErrBrowserKeyInvalid, http.StatusBadRequest},
		{"denied", browserterminal.ErrForbidden, http.StatusNotFound},
		{"invalid ticket", browserterminal.ErrTicketInvalid, http.StatusNotFound},
		{"invalid key with IO", errors.Join(browserterminal.ErrBrowserKeyInvalid, syscall.EIO), http.StatusServiceUnavailable},
		{"denied with IO", errors.Join(browserterminal.ErrForbidden, syscall.EIO), http.StatusServiceUnavailable},
		{"invalid ticket with IO", errors.Join(browserterminal.ErrTicketInvalid, syscall.EIO), http.StatusServiceUnavailable},
		{"closed", browserterminal.ErrSessionClosed, http.StatusConflict},
		{"edge down", browserterminal.ErrMachineEdgeUnavailable, http.StatusConflict},
		{"sign-in ended", browserterminal.ErrSessionInactive, http.StatusUnauthorized},
		{"too many tickets", browserterminal.TooManyPendingTicketsError{RetryAfter: 7 * time.Second}, http.StatusTooManyRequests},
		{"closed with IO", errors.Join(browserterminal.ErrSessionClosed, syscall.EIO), http.StatusServiceUnavailable},
		{"edge down with IO", errors.Join(browserterminal.ErrMachineEdgeUnavailable, syscall.EIO), http.StatusServiceUnavailable},
		{"too many tickets with IO", errors.Join(browserterminal.TooManyPendingTicketsError{RetryAfter: time.Second}, syscall.EIO), http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, logs, reference := diagnosticRequest("/v1/terminal-sessions/private-session/browser-ticket")
			response := httptest.NewRecorder()
			writeTerminalBrowserTicket(response, request, nil, browserterminal.Ticket{}, "", browserterminal.Decision{}, tc.cause)
			if response.Code != tc.status {
				t.Fatalf("status=%d want%d", response.Code, tc.status)
			}
			if tc.status < 500 {
				if logs.Len() != 0 {
					t.Fatal("expected rejection produced operational log")
				}
				return
			}
			var body ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Error.Code != "terminal_unavailable" || body.Error.SupportReference != reference {
				t.Fatal("terminal response lost safe fault reference")
			}
			var event map[string]any
			if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
				t.Fatalf("want one operational event: %v", err)
			}
			if event["errno"] != float64(syscall.EIO) || event["support_reference"] != reference {
				t.Fatal("terminal fault lost original IO evidence")
			}
			if strings.Contains(response.Body.String()+logs.String(), "private-session") {
				t.Fatal("private terminal identity leaked")
			}
		})
	}
}

// Slice 7 (terminal plan): each ticket refusal has its own code, so the console can say what is wrong
// instead of showing "No access" for a lost edge connection or a ticket cap.
func TestTerminalBrowserTicketRefusalsCarryTheirOwnCode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cause      error
		status     int
		code       string
		retryAfter string
	}{
		{"closed owner terminal", browserterminal.ErrSessionClosed, http.StatusConflict, "terminal_session_closed", ""},
		{"machine edge down", browserterminal.ErrMachineEdgeUnavailable, http.StatusConflict, "machine_edge_unavailable", ""},
		{"ticket cap", browserterminal.TooManyPendingTicketsError{RetryAfter: 7 * time.Second}, http.StatusTooManyRequests, "too_many_pending_tickets", "7"},
		{"sign-in ended", browserterminal.ErrSessionInactive, http.StatusUnauthorized, "unauthenticated", ""},
		{"not yours", browserterminal.ErrForbidden, http.StatusNotFound, "terminal_session_not_found", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, _, _ := diagnosticRequest("/v1/terminal-sessions/session/browser-ticket")
			response := httptest.NewRecorder()
			writeTerminalBrowserTicket(response, request, nil, browserterminal.Ticket{}, "", browserterminal.Decision{}, tc.cause)
			var body ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if response.Code != tc.status || body.Error.Code != tc.code || response.Header().Get("Retry-After") != tc.retryAfter {
				t.Fatalf("status %d code %q Retry-After %q; want %d %q %q", response.Code, body.Error.Code, response.Header().Get("Retry-After"), tc.status, tc.code, tc.retryAfter)
			}
		})
	}
}
