//go:build linux

package mobile

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/link/pipe"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	hostserver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// workspaceServer is a server where Personal and team ws3 each hold a machine named "mac" at different addresses.
type workspaceServer struct {
	mu        sync.Mutex
	requests  []*url.URL
	failLists bool                // the machine list is refused
	private   []string            // the personal workspace's domains before the server's; "www" has a public record of its own there
	domain    string              // the server's own local access domain, "" for example.test
	hook      func(*http.Request) // runs before each request is answered
}

var workspaceMachines = map[string]api.UserMachine{
	"personal": {ID: "mch_p", Alias: "mac", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"},
	"ws3":      {ID: "mch_t", Alias: "mac", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.2.9"},
}

func (ws *workspaceServer) serve(w http.ResponseWriter, r *http.Request) {
	ws.mu.Lock()
	ws.requests = append(ws.requests, r.URL)
	fail, hook, private, own := ws.failLists, ws.hook, ws.private, cmp.Or(ws.domain, "example.test")
	ws.mu.Unlock()
	if hook != nil {
		hook(r)
	}
	domains, _ := json.Marshal(append(slices.Clone(private), own))
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/v1/workspaces":
		_, _ = io.WriteString(w, `{"data":{"items":[{"id":"personal","name":"Personal","kind":"personal","role":"owner","machine_domains":`+string(domains)+`},`+
			`{"id":"ws3","name":"Workspace 3","kind":"team","role":"member"},`+
			`{"id":"sso","name":"SSO team","kind":"team","role":"member","sso_required":true,"sso_signed_in":false}]}}`)
	case r.URL.Path == "/v1/machines" && fail:
		refuse(w, http.StatusBadRequest, "invalid_request")
	case r.URL.Path == "/v1/machines":
		items := []api.UserMachine{}
		if m, ok := workspaceMachines[r.URL.Query().Get("workspace")]; ok {
			items = append(items, m)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": items,
			"pagination": map[string]any{"limit": 200, "offset": 0, "total": len(items), "next_offset": nil}}})
	case strings.HasPrefix(r.URL.Path, "/v1/private-names/"):
		_, _ = io.WriteString(w, `{"data":{"points_to_computer":`+strconv.FormatBool(!strings.Contains(r.URL.Path, "/www."))+`}}`)
	case r.URL.Path == "/v1/machines/mch_p":
		_ = json.NewEncoder(w).Encode(map[string]any{"data": workspaceMachines["personal"]})
	case r.URL.Path == "/v1/terminal-sessions/details":
		_, _ = io.WriteString(w, `{"data":{"grants":[]}}`)
	case r.URL.Path == "/v1/terminal-sessions":
		_, _ = io.WriteString(w, `{"data":{"items":[],"pagination":{"limit":`+r.URL.Query().Get("limit")+`,"offset":0,"total":0,"next_offset":null}}}`)
	case r.URL.Path == "/v1/tunnels":
		_, _ = io.WriteString(w, `{"data":{"items":[],"total":0}}`)
	case r.URL.Path == "/v1/team-inbox/requests":
		_, _ = io.WriteString(w, `{"data":{"items":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null}}}`)
	case r.URL.Path == "/v1/machines/mch_p/terminal-sessions":
		_, _ = io.WriteString(w, `{"data":{"items":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null}}}`)
	case r.URL.Path == "/v1/client-configuration":
		_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","local_access_base_domain":"`+own+`"}}`)
	case r.URL.Path == "/v1/machine-services": // account-wide, as the server's: the inventory picks the selected machines
		expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		_, _ = io.WriteString(w, `{"data":{"items":[{"machine_id":"mch_p","alias":"mac","services":[{"port":8000}],"expires_at":"`+expires+`"},`+
			`{"machine_id":"mch_t","alias":"mac","services":[{"port":8000}],"expires_at":"`+expires+`"}]}}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/inbox/native"): // the native Inbox grant
		machineID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/machines/"), "/inbox/native")
		var body struct {
			Operation string   `json:"operation"`
			FileIDs   []string `json:"file_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Operation == "list" { // one credential for the listing itself, as machineCore's server
			body.FileIDs = []string{""}
		}
		credentials := []api.MachineInboxCredential{}
		for _, id := range body.FileIDs {
			credentials = append(credentials, api.MachineInboxCredential{FileID: id, OperationID: "inbox-" + body.Operation + "-" + id, Token: body.Operation + ":" + id, ExpiresAt: time.Now().Add(time.Minute)})
		}
		stream := json.RawMessage(`{"delivery_id":"inbox_1","environment_id":"env_1","machine_generation":3,"descriptor":{"source_machine_id":"` + machineID +
			`","destination_machine_id":"machine_1","auth":{"method":"bearer","token":"stream-token","expires_at":"2099-01-01T00:00:00Z","scopes":["file:transfer"],"access_session_id":"session_1"}}}`)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"stream": stream, "credentials": credentials}})
	default:
		refuse(w, http.StatusBadRequest, "invalid_request")
	}
}

func (ws *workspaceServer) seen() []*url.URL {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return append([]*url.URL(nil), ws.requests...)
}

func workspaceCore(t *testing.T) (*Core, *apiPlatform, *workspaceServer) {
	t.Helper()
	ws := &workspaceServer{}
	c, p := apiCore(t, ws.serve)
	if err := os.WriteFile(c.domainFile(), []byte("example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	networkDNS(t, c)
	publicDNS(t, "home.example.org", "short.example")
	return c, p, ws
}

// publicDNS answers for the two public resolvers: private domains have their records, every other name is another site's.
func publicDNS(t *testing.T, private ...string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m dnsmessage.Message
		if err := m.Unpack(body); err != nil || len(m.Questions) != 1 {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		m.Response = true
		q := m.Questions[0]
		label, domain, _ := strings.Cut(strings.TrimSuffix(q.Name.String(), "."), ".")
		answer := func(kind dnsmessage.Type, body dnsmessage.ResourceBody) {
			m.Answers = append(m.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: kind, Class: q.Class}, Body: body})
		}
		switch ours := slices.Contains(private, domain); {
		case q.Type == dnsmessage.TypeA && ours:
			answer(q.Type, &dnsmessage.AResource{A: netip.MustParseAddr(splitdns.BrowserGatewayIP).As4()})
		case q.Type == dnsmessage.TypeA:
			answer(q.Type, &dnsmessage.AResource{A: [4]byte{192, 0, 2, 7}})
		case q.Type == dnsmessage.TypeCNAME && ours && label == "_paperboat":
			answer(q.Type, &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("owner.example.test.")})
		}
		packed, err := m.Pack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(packed)
	}))
	previous := privatedomain.Resolvers
	privatedomain.Resolvers = []string{server.URL, server.URL}
	t.Cleanup(func() { privatedomain.Resolvers = previous; server.Close() })
}

// networkDNS is the DNS server of the network the device is on: every name leads to the device itself, as the domains' public
// records do, except internal, hosts of that network's own.
func networkDNS(t *testing.T, c *Core, internal ...string) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, maxDNSMessage)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var parser dnsmessage.Parser
			header, err := parser.Start(buf[:n])
			if err != nil {
				continue
			}
			question, err := parser.Question()
			if err != nil {
				continue
			}
			var answer *netip.Addr
			if question.Type == dnsmessage.TypeA {
				addr := netip.MustParseAddr(splitdns.BrowserGatewayIP)
				if slices.Contains(internal, strings.TrimSuffix(question.Name.String(), ".")) {
					addr = netip.MustParseAddr("10.0.0.5")
				}
				answer = &addr
			}
			_, _ = conn.WriteTo(reply(header, &question, dnsmessage.RCodeSuccess, "", answer), from)
		}
	}()
	c.mu.Lock()
	c.dns = []string{conn.LocalAddr().String()}
	c.mu.Unlock()
}

// resolveName is what the device's DNS answers for name: the address, or "" with the response code.
func resolveName(t *testing.T, c *Core, name string) (string, dnsmessage.RCode) {
	t.Helper()
	d := &resolverDNS{core: c}
	code, addrs := parseAnswer(t, d.answer(context.Background(), query(t, name, dnsmessage.TypeA), "udp"))
	if len(addrs) != 1 {
		return "", code
	}
	return addrs[0].String(), code
}

func waitEvent(t *testing.T, p *eventPlatform, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case event := <-p.events:
			if match(event) {
				return event
			}
		case <-deadline:
			t.Fatal("the expected event did not arrive")
		}
	}
}

// What only waits for the company sign-in names the team in use and makes the app read the workspaces again.
func TestARunOutCompanySignInIsSaidByTheTeamsName(t *testing.T) {
	c, p, _ := workspaceCore(t)
	call(t, c, "workspace.set", `{"id":"ws3"}`)
	for team, want := range map[string]string{"ws3": "Workspace 3", "acme": "acme", "": "a team"} {
		refused := &api.APIError{Status: http.StatusForbidden, Code: api.TeamSSORequiredCode, Details: map[string]any{"team_id": team}}
		got := c.shown("machines", apiFailure("Paperboat could not load your machines", refused))
		if got.code != companySignInCode || got.text() != "Your company sign-in for "+want+" has run out." {
			t.Errorf("team %q: %s, %q", team, got.code, got.text())
		}
	}
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool {
		kinds, _ := e["kinds"].([]any)
		return e["type"] == "data.changed" && len(kinds) == 1 && kinds[0] == "workspaces"
	})
}

func TestWorkspaceSwitchMovesNamesAndScopesEveryRequest(t *testing.T) {
	c, p, ws := workspaceCore(t)
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, "mac.example.test."); addr != "100.127.1.7" {
		t.Fatalf("before the switch mac = %q; want Personal's 100.127.1.7", addr)
	}
	if got := call(t, c, "core.state", "{}")["workspace"].(map[string]any); got["id"] != "personal" {
		t.Fatalf("state workspace = %v; want personal", got)
	}

	out := call(t, c, "workspace.set", `{"id":"ws3"}`)
	if current := out["current"].(map[string]any); current["id"] != "ws3" || current["name"] != "Workspace 3" || current["kind"] != "team" {
		t.Fatalf("workspace.set = %v", out)
	}
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "workspace" && e["id"] == "ws3" })
	if addr, _ := resolveName(t, c, "mac.example.test."); addr != "100.127.2.9" {
		t.Fatalf("after the switch mac = %q; want ws3's 100.127.2.9", addr)
	}
	if got := call(t, c, "core.state", "{}")["workspace"].(map[string]any); got["id"] != "ws3" {
		t.Fatalf("state workspace = %v; want ws3", got)
	}
	listed := call(t, c, "machines.list", "{}")
	if machines := listed["machines"].([]any); len(machines) != 1 || machines[0].(map[string]any)["id"] != "mch_t" || listed["workspace"] != "ws3" {
		t.Fatalf("machines after the switch = %v; want ws3's only, labelled ws3", listed)
	}
	if terminals := call(t, c, "terminals.list", `{"limit":50}`); terminals["workspace"] != "ws3" {
		t.Fatalf("terminals.list = %v; want it labelled ws3", terminals)
	}

	list := call(t, c, "workspaces.list", "{}")
	items := list["items"].([]any)
	if list["current"] != "ws3" || len(items) != 3 {
		t.Fatalf("workspaces.list = %v", list)
	}
	if sso := items[2].(map[string]any); sso["ssoRequired"] != true || sso["ssoSignedIn"] != false {
		t.Fatalf("sso item = %v", sso)
	}
	for args, want := range map[string]string{`{"id":"sso"}`: companySignInCode, `{"id":"gone"}`: "not_found", `{"id":"Not A Slug"}`: "invalid_request", `{}`: "invalid_request"} {
		if code := callCode(c, "workspace.set", args); code != want {
			t.Errorf("workspace.set %s = %q; want %q", args, code, want)
		}
	}
	if saved := c.savedWorkspace("acct_me"); saved.ID != "ws3" {
		t.Errorf("saved workspace = %v; want ws3", saved)
	}
	if saved := c.savedWorkspace("acct_other"); saved.ID != "personal" {
		t.Errorf("another account's saved workspace = %v; want personal", saved)
	}

	// Every workspace resource request carries the selection; the workspace list carries none.
	switched := false
	for _, u := range ws.seen() {
		scope := u.Query().Get("workspace")
		switch {
		case u.Path == "/v1/workspaces":
			switched = true // the first list is workspace.set's
			if u.Query().Has("workspace") {
				t.Errorf("%s carries a workspace", u)
			}
		case clientapi.WorkspaceScopedPath(u.Path) && !switched && scope != "personal",
			clientapi.WorkspaceScopedPath(u.Path) && switched && scope != "ws3":
			t.Errorf("%s: workspace %q", u, scope)
		}
	}
}

// workspaceVPN runs the core's VPN on a pipe, with another app's stack on the device in front of it.
func workspaceVPN(t *testing.T, c *Core) *stack.Stack {
	t.Helper()
	vpnLink, appLink := pipe.New("", "", vpnMTU)
	v, err := c.stackOn(func() (stack.LinkEndpoint, error) { return vpnLink, nil }, c.session)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.vpn = v
	c.mu.Unlock()
	return appStack(t, appLink)
}

func dialMachine(ctx context.Context, app *stack.Stack, addr [4]byte, port uint16) (*gonet.TCPConn, error) {
	return gonet.DialContextTCP(ctx, app, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(addr), Port: port}, ipv4.ProtocolNumber)
}

func TestWorkspaceSwitchDropsTheOldWorkspaceEvenWhenTheRefreshFails(t *testing.T) {
	c, p, ws := workspaceCore(t)
	call(t, c, "machines.list", "{}")
	app := workspaceVPN(t, c)
	c.mu.Lock()
	old := c.vpn
	c.mu.Unlock()
	machineEnds := make(chan net.Conn, 1)
	old.gateway.dialMachine = func(context.Context, string, int) (net.Conn, error) {
		machine, device := net.Pipe()
		machineEnds <- machine
		return device, nil
	}
	if routes := c.inventory.browserRoutes(); routes["8000.mac.example.test"].MachineID != "mch_p" {
		t.Fatalf("routes before the switch = %v", routes)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	flow, err := dialMachine(ctx, app, [4]byte{100, 127, 1, 7}, 8000)
	if err != nil {
		t.Fatalf("flow to Personal's mac: %v", err)
	}
	defer flow.Close()
	<-machineEnds
	_, oldScope := c.session.selected()

	ws.mu.Lock()
	ws.failLists = true
	ws.mu.Unlock()
	if code := callCode(c, "workspace.set", `{"id":"ws3"}`); code == "" {
		t.Fatal("workspace.set succeeded with the machine list refused; want its error")
	}
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "workspace" && e["id"] == "ws3" })

	// The live flow to the old workspace's machine is reset.
	_ = flow.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := flow.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("old flow read = %v; want it closed by the switch", err)
	}
	// The VPN stays on with a fresh stack, guard and gateway.
	c.mu.Lock()
	now := c.vpn
	c.mu.Unlock()
	if now == nil || now == old || now.guard == old.guard || c.vpnState()["state"] != "on" {
		t.Fatalf("VPN after the switch: %v (old %p, now %p)", c.vpnState(), old, now)
	}
	// Nothing of the old workspace answers: not the name, the address, a route or the machine page.
	assertOldWorkspaceGone := func() {
		t.Helper()
		if addr, code := resolveName(t, c, "mac.example.test."); addr == "100.127.1.7" || addr == "" && code != dnsmessage.RCodeNameError {
			t.Fatalf("mac after the switch = %q %v", addr, code)
		}
		if _, ok := c.inventory.machineAt(netip.MustParseAddr("100.127.1.7")); ok {
			t.Fatal("Personal's address still maps to a machine")
		}
		if route, ok := c.inventory.browserRoutes()["8000.mac.example.test"]; ok && route.MachineID == "mch_p" {
			t.Fatal("Personal's browser route survived the switch")
		}
		if host := c.inventory.pageHost(netip.MustParseAddr("100.127.1.7")); host != "" {
			t.Fatalf("Personal's machine page %q survived the switch", host)
		}
		if conn, err := dialMachine(ctx, app, [4]byte{100, 127, 1, 7}, 8000); err == nil {
			_ = conn.Close()
			t.Fatal("a new flow to Personal's address connected after the switch")
		}
	}
	assertOldWorkspaceGone()
	if addr, code := resolveName(t, c, "mac.example.test."); addr != "" || code != dnsmessage.RCodeNameError {
		t.Fatalf("with the refresh failing mac = %q %v; want NXDOMAIN", addr, code)
	}
	// A listing read under the old selection (a refresh that raced the switch) is dropped.
	c.inventory.set(oldScope, []api.UserMachine{workspaceMachines["personal"]}, nil, "example.test")
	assertOldWorkspaceGone()

	ws.mu.Lock()
	ws.failLists = false
	ws.mu.Unlock()
	call(t, c, "machines.list", "{}")
	if addr, _ := resolveName(t, c, "mac.example.test."); addr != "100.127.2.9" {
		t.Fatalf("after a good refresh mac = %q; want ws3's", addr)
	}
	assertOldWorkspaceGone()
}

func isTimeout(err error) bool {
	timeout, ok := err.(net.Error)
	return ok && timeout.Timeout()
}

// stallingInbox puts a machine behind the native Inbox stream whose downloads send a first chunk and then stay in
// flight until the app closes them.
func stallingInbox(t *testing.T) {
	t.Helper()
	nativeInbox(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
}

// nativeInbox puts machine behind the native Inbox stream of every machine, as machineCore does for one.
func nativeInbox(t *testing.T, machine http.HandlerFunc) {
	t.Helper()
	saved := openInboxStream
	openInboxStream = func(context.Context, *session, string, api.AppDeliveryGrant) (func(context.Context) (net.Conn, error), func() error, error) {
		return func(context.Context) (net.Conn, error) {
			serverConn, clientConn := net.Pipe()
			go func() { _ = hostserver.ServeHTTPConnection(context.Background(), serverConn, machine) }()
			return clientConn, nil
		}, func() error { return nil }, nil
	}
	t.Cleanup(func() { openInboxStream = saved })
}

func TestWorkspaceSwitchClosesTerminalsAndTransfersWithAMessage(t *testing.T) {
	c, p, _ := workspaceCore(t)
	stallingInbox(t)
	// A terminal on Personal's machine, retrying its attach.
	term := &terminal{core: c, handle: "t_old", machineID: "mch_p", machineName: "mac", sessionID: "ts_1", kick: make(chan struct{}, 1),
		cols: 80, rows: 24, queue: resolver.NewTerminalInputQueue(256)}
	term.ctx, term.cancel = context.WithCancel(c.lifetime)
	c.mu.Lock()
	c.terminals[term.handle] = term
	s := c.session
	c.mu.Unlock()
	go term.run(s)
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool {
		return e["type"] == "terminal" && e["handle"] == "t_old" && e["state"] == "reconnecting"
	})
	// A download from Personal's machine, in flight.
	id := call(t, c, "machines.inboxDownload", `{"machineId":"mch_p","fileId":"0123456789abcdef","name":"notes.txt"}`)["transferId"].(string)
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool {
		return e["type"] == "transfer" && e["transferId"] == id && e["state"] == "sending"
	})

	call(t, c, "workspace.set", `{"id":"ws3"}`)
	closed := waitEvent(t, &p.eventPlatform, func(e map[string]any) bool {
		return e["type"] == "terminal" && e["handle"] == "t_old" && e["state"] == "closed"
	})
	if closed["message"] != "Switched to Workspace 3; reopen this terminal there." {
		t.Fatalf("terminal closed with %v", closed)
	}
	cancelled := waitEvent(t, &p.eventPlatform, func(e map[string]any) bool {
		return e["type"] == "transfer" && e["transferId"] == id && e["state"] == "cancelled"
	})
	if cancelled["message"] != "Switched to Workspace 3; start this transfer again there." {
		t.Fatalf("transfer cancelled with %v", cancelled)
	}
	assertNoTemps(t, c)
	c.mu.Lock()
	terminals, transfers := len(c.terminals), len(c.transfers)
	c.mu.Unlock()
	if terminals != 0 || transfers != 0 {
		t.Fatalf("%d terminals and %d transfers survived the switch", terminals, transfers)
	}
}

func TestSignOutDropsTheAccountsNamesAddressesAndFlows(t *testing.T) {
	c, _, _ := workspaceCore(t)
	call(t, c, "machines.list", "{}")
	app := workspaceVPN(t, c)
	var namedWhileClosing atomic.Bool // the flow is closed while the VPN stops: the name must be gone by then
	c.mu.Lock()
	c.vpn.gateway.dialMachine = func(context.Context, string, int) (net.Conn, error) {
		_, device := net.Pipe() // the machine end is never read: the flow stays open until something closes it
		return closeWatch{device, func() {
			if _, ok := c.inventory.machineNamed("mac"); ok {
				namedWhileClosing.Store(true)
			}
		}}, nil
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	flow, err := dialMachine(ctx, app, [4]byte{100, 127, 1, 7}, 8000)
	if err != nil {
		t.Fatalf("flow to mac before sign-out: %v", err)
	}
	defer flow.Close()
	_, oldScope := c.session.selected()

	_, _ = c.signOut(nil) // the test server refuses the revoke; the device is signed out either way

	_ = flow.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := flow.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("flow read after sign-out = %v; want it closed", err)
	}
	if namedWhileClosing.Load() {
		t.Fatal("mac still resolved while sign-out was stopping the VPN; names must stop first")
	}
	// A refresh that was in flight for the signed-out account lands late: it is dropped.
	c.inventory.set(oldScope, []api.UserMachine{workspaceMachines["personal"]}, nil, "example.test")
	// The domain is unpinned too, so the device no longer answers for it: the name goes upstream (none here, SERVFAIL)
	// and is never answered with the old address.
	if addr, code := resolveName(t, c, "mac.example.test."); addr != splitdns.BrowserGatewayIP {
		t.Fatalf("mac after sign-out = %q %v; want it left to the network's DNS", addr, code)
	}
	if _, ok := c.inventory.machineAt(netip.MustParseAddr("100.127.1.7")); ok || len(c.inventory.browserRoutes()) != 0 {
		t.Fatal("the signed-out account's address or routes still answer")
	}
	if domain := c.inventory.localDomain(); domain != "" {
		t.Fatalf("local domain after sign-out = %q; want none", domain)
	}
	// The next VPN (the next account's) refuses the old address at once.
	vpnLink, appLink := pipe.New("", "", vpnMTU)
	v, err := c.newStack(vpnLink, &session{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.close)
	if conn, err := dialMachine(ctx, appStack(t, appLink), [4]byte{100, 127, 1, 7}, 8000); err == nil {
		_ = conn.Close()
		t.Fatal("a flow to the signed-out account's address connected")
	}
}

var ws3 = workspace{ID: "ws3", Name: "Workspace 3", Kind: "team", Role: "member"}

// switchOnce switches c to ws3 the first time a request matches, from inside the server: the switch lands while the
// call that sent the request is between reading and using the answer.
func switchOnce(t *testing.T, c *Core, s *session, match func(*http.Request) bool) func(*http.Request) {
	var once sync.Once
	return func(r *http.Request) {
		if match(r) {
			once.Do(func() {
				if _, err := c.switchWorkspace(s, ws3, "", ""); err != nil {
					t.Errorf("switch: %v", err)
				}
			})
		}
	}
}

func TestWorkspaceSwitchDuringATerminalOpenOrAListRefusesTheStaleResult(t *testing.T) {
	c, _, ws := workspaceCore(t)
	s := c.session
	ws.mu.Lock()
	ws.hook = switchOnce(t, c, s, func(r *http.Request) bool { return r.URL.Path == "/v1/machines/mch_p" })
	ws.mu.Unlock()
	if code := callCode(c, "terminal.open", `{"machineId":"mch_p","sessionId":"ts_1"}`); code != "conflict" {
		t.Fatalf("terminal.open across a switch = %q; want conflict", code)
	}
	c.mu.Lock()
	open := len(c.terminals)
	c.mu.Unlock()
	if open != 0 {
		t.Fatalf("%d terminals registered under the old workspace", open)
	}

	if _, err := c.switchWorkspace(s, personalWorkspace, "", ""); err != nil {
		t.Fatal(err)
	}
	ws.mu.Lock()
	ws.hook = switchOnce(t, c, s, func(r *http.Request) bool {
		return r.URL.Path == "/v1/machines" && r.URL.Query().Get("workspace") == "personal"
	})
	ws.mu.Unlock()
	if code := callCode(c, "machines.list", "{}"); code != "conflict" {
		t.Fatalf("machines.list across a switch = %q; want conflict", code)
	}
	if addr, _ := resolveName(t, c, "mac.example.test."); addr != "100.127.2.9" {
		t.Fatalf("after the late Personal listing mac = %q; want ws3's", addr)
	}
}

// closeWatch is a machine connection that reports when the VPN closes it.
type closeWatch struct {
	net.Conn
	closing func()
}

func (w closeWatch) Close() error { w.closing(); return w.Conn.Close() }

func TestTransferStartedAcrossASwitchIsCancelledNotRun(t *testing.T) {
	c, p, _ := workspaceCore(t)
	// A download registered, then a switch, then its runner starts: it reports cancelled with the reason, never runs.
	tr := &transfer{id: "x_1", machineID: "mch_p", fileID: "0123456789abcdef", name: "a.txt", incoming: true, sent: map[string]int64{}}
	c.mu.Lock()
	ctx, cancel, err := c.addTransfer(c.session, tr)
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !tr.running() {
		t.Fatal("a registered transfer is not marked running, so a switch would not cancel it")
	}
	c.cancelAllTransfers("Switched to Workspace 3; start this transfer again there.")
	c.runClaimed(ctx, cancel, tr)
	if e := waitTransfer(t, &p.eventPlatform, "cancelled"); e["message"] != "Switched to Workspace 3; start this transfer again there." {
		t.Fatalf("cancelled event = %v", e)
	}
	assertNoTemps(t, c)

	// One waiting for Retry, dropped by a switch after Retry looked it up: Retry says it is gone and nothing runs.
	idle := &transfer{id: "x_2", machineID: "mch_p", fileID: "0123456789abcdef", name: "b.txt", incoming: true, sent: map[string]int64{}}
	c.mu.Lock()
	c.transfers[idle.id] = idle
	c.mu.Unlock()
	c.cancelAllTransfers("Switched to Workspace 3; start this transfer again there.")
	if c.startTransfer(idle) || idle.running() {
		t.Fatal("a transfer dropped by a switch started on Retry")
	}
	if code := callCode(c, "files.retry", `{"transferId":"x_2"}`); code != "not_found" {
		t.Fatalf("files.retry of a dropped transfer = %q; want not_found", code)
	}
}

// signOutOnce signs c out the first time a request matches, from inside the server: the sign-out lands while the call
// that sent the request waits for its answer.
func signOutOnce(c *Core, match func(*http.Request) bool) func(*http.Request) {
	var once sync.Once
	return func(r *http.Request) {
		if match(r) {
			once.Do(func() { _, _ = c.signOut(nil) })
		}
	}
}

func TestListRepliesInFlightAtSignOutAreRefused(t *testing.T) {
	for _, tc := range []struct{ method, args, path string }{
		{"machines.list", `{}`, "/v1/machines"},
		{"terminals.list", `{}`, "/v1/terminal-sessions"},
		{"terminals.details", `{"ids":["ts_1"]}`, "/v1/terminal-sessions/details"},
		{"tunnels.list", `{}`, "/v1/tunnels"},
		{"teamInbox.requests", `{}`, "/v1/team-inbox/requests"},
		{"teamInbox.transfers", `{}`, "/v1/team-inbox/requests"},
		{"machines.inbox", `{"machineId":"mch_p"}`, "/v1/machines/mch_p/inbox/native"},
		{"terminal.sessions", `{"machineId":"mch_p"}`, "/v1/machines/mch_p/terminal-sessions"},
		{"workspaces.list", `{}`, "/v1/workspaces"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			c, _, ws := workspaceCore(t)
			nativeInbox(t, func(w http.ResponseWriter, _ *http.Request) { inboxList(w, 0) })
			if _, err := c.Call(tc.method, tc.args); err != nil { // the fake answers are valid: the refusal below is the check's
				t.Fatalf("%s while signed in: %v", tc.method, err)
			}
			ws.mu.Lock()
			ws.hook = signOutOnce(c, func(r *http.Request) bool { return r.URL.Path == tc.path })
			ws.mu.Unlock()
			if out, err := c.Call(tc.method, tc.args); err == nil || !strings.Contains(err.Error(), `"signed_out"`) {
				t.Fatalf("%s answered after sign-out: %s %v; want signed_out and no rows", tc.method, out, err)
			}
		})
	}
}

func TestInventoryGenerationNeverGoesBack(t *testing.T) {
	c, _, _ := workspaceCore(t)
	call(t, c, "machines.list", "{}")
	switching := c.scopes.Add(1)              // a switch takes its generation...
	c.inventory.clear(c.scopes.Add(1), false) // ...sign-out clears with a later one...
	c.inventory.clear(switching, true)        // ...then the switch's own clear runs
	// A refresh read under the switch's generation (the signed-out account's machines) lands last.
	c.inventory.set(switching, []api.UserMachine{workspaceMachines["personal"]}, nil, "example.test")
	if _, ok := c.inventory.machineAt(netip.MustParseAddr("100.127.1.7")); ok {
		t.Fatal("the signed-out account's address answers again: the generation went back")
	}
	if _, ok := c.inventory.machineNamed("mac"); ok {
		t.Fatal("the signed-out account's name answers again: the generation went back")
	}
}

// TestSignOutDuringASwitchLeavesNothingOfTheSession pins the order once a switch has drawn its generation: a sign-out
// landing then draws a newer one, so the switch's own clear and any later refresh of the old session are dropped and
// the domain stays gone. The gap the fix closed (between the session check and the draw) no longer exists for a hook
// to reach; TestSwitchAndSignOutRacedNeverLeaveTheSessionANewerGeneration covers it by racing the two.
func TestSignOutDuringASwitchLeavesNothingOfTheSession(t *testing.T) {
	c, _, _ := workspaceCore(t)
	call(t, c, "machines.list", "{}")
	s := c.session
	hook := func(core *Core) {
		if core == c {
			_, _ = c.signOut(nil) // sign-out lands right after the switch drew its generation
		}
	}
	afterSwitchDecided.Store(&hook)
	t.Cleanup(func() { afterSwitchDecided.Store(nil) })
	if _, err := c.switchWorkspace(s, ws3, "", ""); err == nil {
		t.Fatal("a switch overtaken by sign-out succeeded")
	}
	// A refresh of the signed-out session still in flight reads its selection's generation now, and lands.
	_, scope := s.selected()
	c.inventory.set(scope, []api.UserMachine{workspaceMachines["personal"]}, nil, "example.test")
	if _, ok := c.inventory.machineNamed("mac"); ok {
		t.Fatal("the signed-out account's machine came back: its session carried a generation newer than sign-out's")
	}
	if domain := c.inventory.localDomain(); domain != "" {
		t.Fatalf("local domain after sign-out = %q; want none", domain)
	}
}

// TestSwitchAndSignOutRacedNeverLeaveTheSessionANewerGeneration races a switch against the sign-out of its session.
// Whatever the order, the signed-out session's generation must stay below the inventory's, so a refresh of it can
// never be accepted. Before the fix both drew outside the decision's critical section, and a switch whose session check
// passed just before sign-out could draw after it: then s.scope == i.scope and the late refresh landed. That gap is a
// few instructions wide, so this catches the old code only sometimes (-race and many rounds widen the odds), while
// the fixed code passes every interleaving.
func TestSwitchAndSignOutRacedNeverLeaveTheSessionANewerGeneration(t *testing.T) {
	c, _, _ := workspaceCore(t)
	_, _ = c.signOut(nil) // each round signs in afresh (signInTest saves a new profile)
	for round := range 100 {
		s := signInTest(t, c)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = c.switchWorkspace(s, ws3, "", "") }()
		go func() { defer wg.Done(); _, _ = c.signOut(nil) }()
		wg.Wait()
		_, sessionScope := s.selected()
		c.inventory.mu.RLock()
		inventoryScope := c.inventory.scope
		c.inventory.mu.RUnlock()
		if sessionScope >= inventoryScope {
			t.Fatalf("round %d: the signed-out session holds generation %d, the inventory %d", round, sessionScope, inventoryScope)
		}
		c.inventory.set(sessionScope, []api.UserMachine{workspaceMachines["personal"]}, nil, "example.test")
		if _, ok := c.inventory.machineNamed("mac"); ok {
			t.Fatalf("round %d: a refresh of the signed-out session was accepted", round)
		}
	}
}

// signInTest signs c in again as acct_me, as apiCore does, with a session generation drawn as openSession draws it.
func signInTest(t *testing.T, c *Core) *session {
	t.Helper()
	profile := config.Profile{Version: config.ProfileVersion, Issuer: c.issuer, CLIClientSessionID: "cli_1", MachineID: "machine_1", Account: config.Account{ID: "acct_me"},
		AccessExpiresAt: time.Now().Add(time.Hour)}
	if err := c.store.Save(profile, config.Credential{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	s := &session{profile: profile, source: (&auth.Source{Store: c.store, Issuer: c.issuer}).WithContext(c.lifetime), issuer: c.issuer}
	c.mu.Lock()
	s.scope = c.scopes.Add(1)
	c.session = s
	c.mu.Unlock()
	return s
}

func TestRetryOfAKeptSendAfterSignOutFindsNothing(t *testing.T) {
	c, ap := apiCore(t, func(w http.ResponseWriter, _ *http.Request) { refuse(w, http.StatusBadRequest, "invalid_request") })
	fd := detachedFD(t, "a.txt", "a")
	id := transferID(t)(c.SendFiles("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"a.txt","size":1}]`, fd)))
	waitTransfer(t, &ap.eventPlatform, "failed")
	idle(t, c, id) // kept for Retry with its file open
	_, _ = c.signOut(nil)
	if fdOpen(fd) {
		t.Fatal("sign-out left the kept send's file open")
	}
	if code := callCode(c, "files.retry", `{"transferId":"`+id+`"}`); code != "not_found" {
		t.Fatalf("files.retry after sign-out = %q; want not_found", code)
	}
}

func TestNothingRegistersForASignedOutSession(t *testing.T) {
	c, _, _ := workspaceCore(t)
	s := c.session
	_, _ = c.signOut(nil)
	fd := detachedFD(t, "a.txt", "a")
	if _, err := c.SendFiles("mch_p", fmt.Sprintf(`[{"fd":%d,"name":"a.txt","size":1}]`, fd)); err == nil || !strings.Contains(err.Error(), `"signed_out"`) {
		t.Fatalf("send after sign-out = %v; want signed_out", err)
	}
	if fdOpen(fd) {
		t.Fatal("a refused send kept its file open")
	}
	if code := callCode(c, "machines.inboxDownload", `{"machineId":"mch_p","fileId":"0123456789abcdef","name":"a.txt"}`); code != "signed_out" {
		t.Fatalf("download after sign-out = %q; want signed_out", code)
	}
	// A call that read the session just before sign-out swept the transfers registers nothing either.
	c.mu.Lock()
	_, _, err := c.addTransfer(s, &transfer{id: "x_late", machineID: "mch_p", sent: map[string]int64{}})
	left := len(c.transfers)
	c.mu.Unlock()
	if err == nil || left != 0 {
		t.Fatalf("late registration = %v with %d transfers; want signed_out and none", err, left)
	}
}

func TestARefreshInFlightAtSignOutPinsNoDomain(t *testing.T) {
	c, _, ws := workspaceCore(t)
	if err := os.Remove(c.domainFile()); err != nil {
		t.Fatal(err)
	}
	ws.mu.Lock()
	ws.hook = signOutOnce(c, func(r *http.Request) bool { return r.URL.Path == "/v1/client-configuration" })
	ws.mu.Unlock()
	_, _, _ = c.refreshInventory(c.lifetime) // reads the domain only after the machines, so sign-out lands mid-refresh
	if _, err := os.Stat(c.domainFile()); !os.IsNotExist(err) {
		t.Fatalf("the signed-out session's refresh pinned its domain; stat = %v", err)
	}
	if domain := c.inventory.localDomain(); domain != "" {
		t.Fatalf("local domain after sign-out = %q; want none", domain)
	}
	if addr, code := resolveName(t, c, "mac.example.test."); addr != splitdns.BrowserGatewayIP {
		t.Fatalf("mac after sign-out = %q %v; want it left to the network's DNS", addr, code)
	}
}

func TestWorkspaceFallbackAndSavesNeverUndoANewerChoice(t *testing.T) {
	c, p, ws := workspaceCore(t)
	s := c.session
	call(t, c, "workspace.set", `{"id":"ws3"}`)
	// A fallback for a workspace that is no longer selected changes nothing.
	if _, err := c.switchWorkspace(s, personalWorkspace, "gone", "left"); err != nil {
		t.Fatal(err)
	}
	if now, _ := s.selected(); now.ID != "ws3" {
		t.Fatalf("a stale fallback moved the selection to %v", now)
	}

	// A selection that is gone falls back to Personal; the list still answers when the machines cannot be read.
	s.scopeMu.Lock()
	s.workspace = workspace{ID: "left", Name: "Left team", Kind: "team", Role: "member"}
	s.scopeMu.Unlock()
	ws.mu.Lock()
	ws.failLists = true
	ws.mu.Unlock()
	if list := call(t, c, "workspaces.list", "{}"); list["current"] != "personal" {
		t.Fatalf("workspaces.list = %v; want current personal", list)
	}
	event := waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "workspace" && e["id"] == "personal" })
	if message, _ := event["message"].(string); !strings.Contains(message, "Left team") || event["error"] == nil {
		t.Fatalf("fallback event = %v; want the message and the refresh error", event)
	}
	if _, err := os.Stat(c.workspaceFile()); !os.IsNotExist(err) {
		t.Fatalf("Personal is the default, so no choice is saved; stat = %v", err)
	}

	// A save that lands after sign-out writes nothing.
	_, _ = c.signOut(nil)
	s.scopeMu.Lock()
	s.workspace = ws3
	s.scopeMu.Unlock()
	c.saveWorkspace(s, ws3)
	if _, err := os.Stat(c.workspaceFile()); !os.IsNotExist(err) {
		t.Fatalf("a late save recreated the choice after sign-out; stat = %v", err)
	}
}
