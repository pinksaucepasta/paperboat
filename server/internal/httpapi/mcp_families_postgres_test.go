package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// The hosted write and read tools of the remaining families (previews, tunnels, routes, sessions, teams, domains),
// end to end through the MCP session against PostgreSQL: the same wire-up the production router uses
// (server/internal/app), on the fixture's store, accounts and MCP authorizer, with a second server for the SDK
// client. Fixture machine "mcp-host" (alias) is the host of every tunnel and preview below.

// famWire replaces the fixture handler and server with a router that also serves tunnels, previews, workspace
// domains and teams (the base fixture wires only auth, devices, workspaces and machines).
func (f *mcpFixture) famWire() {
	f.t.Helper()
	writer := audit.NewWriter(f.store)
	cursorKey := []byte("0123456789abcdef0123456789abcdef")
	previewStore, err := previewtunnelstore.New(f.store)
	if err != nil {
		f.t.Fatal(err)
	}
	previewAPI, err := previewtunnelapi.NewService(previewStore, cursorKey)
	if err != nil {
		f.t.Fatal(err)
	}
	previewLeases, err := previewv1.NewService(previewStore, previewv1.Config{
		EndpointDomain: "preview.example.test", CursorKey: cursorKey,
		AttachmentReadiness: endpoints.PreviewReadiness{DB: f.store},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	tunnelRepo, err := tunnelv1.NewRepository(f.store)
	if err != nil {
		f.t.Fatal(err)
	}
	builder, err := tunnelv1.NewEndpointBuilder("https://tunnels.example.test")
	if err != nil {
		f.t.Fatal(err)
	}
	tunnels, err := tunnelv1.NewService(tunnelRepo, tunnelv1.Config{EndpointBuilder: builder, CursorKey: cursorKey})
	if err != nil {
		f.t.Fatal(err)
	}
	resources, err := tunnelv1.NewResourceService(tunnelRepo, tunnelv1.ResourceConfig{CursorKey: cursorKey})
	if err != nil {
		f.t.Fatal(err)
	}
	f.handler = authTestOriginHandler{next: NewRouter(Options{
		Config: f.cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:       auth.NewService(f.store, writer, testauth.FakeWorkOSVerifier{}, []string{"test-mcp-key"}, true, "https://login.example.test"),
		DeviceAuth: auth.NewDeviceService(f.store, writer, f.cfg.CLIAuth, []string{"test-mcp-session-key"}),
		Workspaces: workspace.New(f.store), Machines: usermachines.New(f.store, writer, usermachines.Policy{}, nil),
		Teams:            teams.NewService(f.store),
		Tunnels:          tunnels,
		TunnelResources:  resources,
		PreviewLogs:      resources,
		PreviewLeases:    previewLeases,
		PreviewTunnelAPI: previewAPI,
		Domains: workspacedomain.New(f.store, workspacedomain.Config{
			ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"}),
		MCPVerifier: mcpauth.NewVerifier(f.issuer.URL, f.resource, nil), MCPAuthorizer: f.authorizer, MCPAgents: f.authorizer})}
	f.server = httptest.NewServer(f.handler)
	f.t.Cleanup(f.server.Close)
}

// famApprove runs a risky call the way the console flow intends: the first call is refused with an approval link
// (unchanged, when given, asserts nothing ran yet), the person approves it, and the identical call then runs.
func (f *mcpFixture) famApprove(session *mcp.ClientSession, tool string, args map[string]any, unchanged func()) string {
	f.t.Helper()
	isError, text := f.call(session, tool, args)
	if !isError {
		f.t.Fatalf("%s without approval succeeded: %s", tool, text)
	}
	id := f.approvalID(text)
	if unchanged != nil {
		unchanged()
	}
	if status, out := f.api(http.MethodPost, "/v1/mcp-approvals/"+id+"/approve", "", true, ""); status != http.StatusOK {
		f.t.Fatalf("approve %s (%s) = %d %v", tool, id, status, out)
	}
	isError, text = f.call(session, tool, args)
	if isError {
		f.t.Fatalf("%s after approval failed: %s", tool, text)
	}
	return text
}

func (f *mcpFixture) famJSON(text string) map[string]any {
	f.t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		f.t.Fatalf("tool result is not JSON (%v): %s", err, text)
	}
	return out
}

func famDig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = next[k]
	}
	return cur
}

func (f *mcpFixture) famQuery(query string, args ...any) string {
	f.t.Helper()
	var v string
	if err := f.store.SQL().QueryRowContext(f.t.Context(), query, args...).Scan(&v); err != nil {
		f.t.Fatalf("%v\n%s", err, query)
	}
	return v
}

func (f *mcpFixture) famTunnel(id, name string) {
	f.t.Helper()
	f.exec(`INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,summary_code) VALUES($1,$2,$3,'active','public',1,$4,$5,$6,$2,'pending')`,
		id, f.user, name, testutil.EndpointID(id), "https://"+testutil.EndpointLabel(id)+".tunnels.example.test", f.machine)
}

func (f *mcpFixture) famSession(id, name string) {
	f.t.Helper()
	f.exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,launch_cwd,owner_account,runtime_state) VALUES($1,$2,$3,'/workspace',$4,'running')`,
		id, f.machine, name, f.user)
}

func (f *mcpFixture) famDomain(id, hostname string) {
	f.t.Helper()
	f.exec(`INSERT INTO workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`,
		id, f.user, hostname)
}

// preview_stop is destructive, so it is a risky tool: approval first, then the lease is stopped for good.
func TestHostedMCPPreviewStopFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("previews")

	ownerSession := "ses_mcpfam_" + f.suffix
	f.famSession(ownerSession, "preview-owner")
	previewID := "prv_mcpfam_" + f.suffix
	f.exec(`INSERT INTO preview_leases(owner_session_kind,id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,target_scheme,target_address,access_mode,lease_deadline,allocation_state,edge_state,origin_state,terminal_state,created_at,last_renewed_at) VALUES('foreground',$1,$2,$3,$3,$4,$5,'http','127.0.0.1:3000','public',now()+interval '1 hour','ready','ready','ready','active',now(),now())`,
		previewID, "https://prv-"+f.suffix+".preview.example.test", f.user, f.machine, ownerSession)

	text := f.famApprove(session, "preview_stop", map[string]any{"preview": previewID}, func() {
		if got := f.famQuery(`SELECT terminal_state FROM preview_leases WHERE id=$1`, previewID); got != "active" {
			t.Fatalf("preview terminal_state before approval = %q, want active", got)
		}
	})
	out := f.famJSON(text)
	if out["id"] != previewID || out["state"] != "stopped" || out["endpoint_state"] != "ended" {
		t.Fatalf("preview_stop result = %v", out)
	}
	if got := f.famQuery(`SELECT terminal_state FROM preview_leases WHERE id=$1`, previewID); got != "stopped" {
		t.Fatalf("preview terminal_state = %q, want stopped", got)
	}
	if !f.exists(`SELECT 1 FROM preview_leases WHERE id=$1 AND stopped_at IS NOT NULL`, previewID) {
		t.Fatal("preview stopped_at is null")
	}
}

// tunnel_rename and tunnel_pause are plain writes; tunnel_delete is destructive and needs the approval.
func TestHostedMCPTunnelFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("tunnels")

	tunnelID := "tun_mcpfam_" + f.suffix
	f.famTunnel(tunnelID, "fam-tunnel")

	isError, text := f.call(session, "tunnel_rename", map[string]any{"tunnel": "fam-tunnel", "name": "fam-renamed"})
	out := f.famJSON(text)
	if isError || famDig(out, "tunnel", "name") != "fam-renamed" || famDig(out, "tunnel", "desired_state") != "active" {
		t.Fatalf("tunnel_rename = %v %v (db name %q)", isError, out, f.famQuery(`SELECT name FROM tunnels WHERE id=$1`, tunnelID))
	}
	if got := f.famQuery(`SELECT name FROM tunnels WHERE id=$1`, tunnelID); got != "fam-renamed" {
		t.Fatalf("tunnel name in db = %q, want fam-renamed", got)
	}

	isError, text = f.call(session, "tunnel_pause", map[string]any{"tunnel": "fam-renamed"})
	out = f.famJSON(text)
	if isError || famDig(out, "tunnel", "desired_state") != "paused" {
		t.Fatalf("tunnel_pause = %v %v (db state %q)", isError, out, f.famQuery(`SELECT desired_state FROM tunnels WHERE id=$1`, tunnelID))
	}
	if got := f.famQuery(`SELECT desired_state FROM tunnels WHERE id=$1`, tunnelID); got != "paused" {
		t.Fatalf("tunnel desired_state in db = %q, want paused", got)
	}

	text = f.famApprove(session, "tunnel_delete", map[string]any{"tunnel": "fam-renamed"}, func() {
		if got := f.famQuery(`SELECT desired_state FROM tunnels WHERE id=$1`, tunnelID); got != "paused" {
			t.Fatalf("tunnel desired_state before approval = %q, want paused", got)
		}
	})
	out = f.famJSON(text)
	if famDig(out, "tunnel", "desired_state") != "deleted" {
		t.Fatalf("tunnel_delete result = %v", out)
	}
	if got := f.famQuery(`SELECT desired_state FROM tunnels WHERE id=$1`, tunnelID); got != "deleted" {
		t.Fatalf("tunnel desired_state in db = %q, want deleted", got)
	}
}

// tunnel_domain_remove and tunnel_route_remove are destructive: each needs its own approval, each soft-deletes its row.
func TestHostedMCPTunnelRoutesFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("tunnels")

	tunnelID := "tun_mcpfamr_" + f.suffix
	f.famTunnel(tunnelID, "fam-routes-tunnel")
	routeID := "rte_mcpfam_" + f.suffix
	f.exec(`INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'fam-route','http','managed','origin.example.test','http','127.0.0.1:3000',$3,$3)`,
		routeID, tunnelID, f.user)
	domainID := "dom_mcpfam_" + f.suffix
	hostname := "fam-" + f.suffix + ".example.test"
	f.exec(`INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_state) VALUES($1,$2,$3,$4,$5,'exact','x','t','ready')`,
		domainID, f.user, tunnelID, routeID, hostname)

	text := f.famApprove(session, "tunnel_domain_remove", map[string]any{"tunnel": "fam-routes-tunnel", "hostname": hostname}, func() {
		if f.exists(`SELECT 1 FROM tunnel_domains WHERE id=$1 AND deleted_at IS NOT NULL`, domainID) {
			t.Fatal("tunnel domain deleted before approval")
		}
	})
	out := f.famJSON(text)
	if out["id"] != domainID || out["hostname"] != hostname {
		t.Fatalf("tunnel_domain_remove result = %v", out)
	}
	if !f.exists(`SELECT 1 FROM tunnel_domains WHERE id=$1 AND deleted_at IS NOT NULL`, domainID) {
		t.Fatal("tunnel domain not deleted in db")
	}

	text = f.famApprove(session, "tunnel_route_remove", map[string]any{"tunnel": "fam-routes-tunnel", "route": "fam-route"}, func() {
		if f.exists(`SELECT 1 FROM tunnel_routes WHERE id=$1 AND deleted_at IS NOT NULL`, routeID) {
			t.Fatal("tunnel route deleted before approval")
		}
	})
	out = f.famJSON(text)
	if out["id"] != routeID || out["name"] != "fam-route" {
		t.Fatalf("tunnel_route_remove result = %v", out)
	}
	if !f.exists(`SELECT 1 FROM tunnel_routes WHERE id=$1 AND deleted_at IS NOT NULL`, routeID) {
		t.Fatal("tunnel route not deleted in db")
	}
}

// session_rename is a plain write; session_close is destructive. Closing an unreachable host queues the close:
// the session's desired_state is closed at once and the operation stays pending until the host applies it.
func TestHostedMCPSessionFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("sessions")

	sessionID := "ses_mcpfamr_" + f.suffix
	f.famSession(sessionID, "orig-session")

	isError, text := f.call(session, "session_rename", map[string]any{
		"environment": "mcp-host", "session": sessionID, "new_name": "renamed-session"})
	out := f.famJSON(text)
	if isError || famDig(out, "data", "session", "name") != "renamed-session" || famDig(out, "data", "environment", "id") != f.machine {
		t.Fatalf("session_rename = %v %v (db name %q)", isError, out, f.famQuery(`SELECT name FROM user_machine_terminal_sessions WHERE id=$1`, sessionID))
	}
	if got := f.famQuery(`SELECT name FROM user_machine_terminal_sessions WHERE id=$1`, sessionID); got != "renamed-session" {
		t.Fatalf("session name in db = %q, want renamed-session", got)
	}

	text = f.famApprove(session, "session_close", map[string]any{"environment": "mcp-host", "session": sessionID}, func() {
		if got := f.famQuery(`SELECT desired_state FROM user_machine_terminal_sessions WHERE id=$1`, sessionID); got == "closed" {
			t.Fatal("session closed before approval")
		}
	})
	out = f.famJSON(text)
	opState, _ := out["operation_state"].(string)
	state, _ := out["state"].(string)
	if out["session_id"] != sessionID || (opState == "pending" && state != "closing") ||
		(opState == "applied" && state != "closed") || (opState != "pending" && opState != "applied") {
		t.Fatalf("session_close result = %v", out)
	}
	if got := f.famQuery(`SELECT desired_state FROM user_machine_terminal_sessions WHERE id=$1`, sessionID); got != "closed" {
		t.Fatalf("session desired_state in db = %q, want closed", got)
	}
}

// team_invite reaches a person outside Paperboat, so it is risky. The mail sender is unconfigured here, which
// still records a usable invitation (as invitation_mail_postgres_test.go shows for the REST route).
func TestHostedMCPTeamInviteFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("teams")

	teamID := "mcpfam-team-" + f.suffix
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'MCP Team')`, teamID, f.user)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, teamID, f.user)
	f.exec(`INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',8,now()-interval '1 hour',now()+interval '60 days')`, "bw_mcpfam_"+f.suffix, teamID)

	email := "invited-" + f.suffix + "@example.test"
	text := f.famApprove(session, "team_invite", map[string]any{"team": teamID, "email": email, "generation": 1}, func() {
		if f.exists(`SELECT 1 FROM team_invitations WHERE team_id=$1 AND recipient_email=$2`, teamID, email) {
			t.Fatal("invitation exists before approval")
		}
	})
	out := f.famJSON(text)
	if out["email"] != email || out["team_id"] != teamID {
		t.Fatalf("team_invite result = %v", out)
	}
	if id, _ := out["invitation_id"].(string); id == "" {
		t.Fatalf("team_invite result has no invitation_id: %v", out)
	}
	if !f.exists(`SELECT 1 FROM team_invitations WHERE team_id=$1 AND recipient_email=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, teamID, email) {
		t.Fatal("pending invitation not in db")
	}
}

// domain_remove is destructive: an unused workspace domain goes away only after approval.
func TestHostedMCPDomainRemoveFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("domains")

	domainID := "wsd_mcpfam_" + f.suffix
	hostname := "unused-" + f.suffix + ".example.test"
	f.famDomain(domainID, hostname)

	text := f.famApprove(session, "domain_remove", map[string]any{"domain": hostname}, func() {
		if !f.exists(`SELECT 1 FROM workspace_domains WHERE id=$1`, domainID) {
			t.Fatal("domain removed before approval")
		}
	})
	out := f.famJSON(text)
	if famDig(out, "data", "removed") != domainID || famDig(out, "data", "hostname") != hostname {
		t.Fatalf("domain_remove result = %v", out)
	}
	if f.exists(`SELECT 1 FROM workspace_domains WHERE id=$1`, domainID) {
		t.Fatal("workspace domain still in db")
	}
}

// machine_availability is a plain write on the base fixture's machines routes: the desired mode and its
// version land in the db, and the unreachable host leaves the outcome pending.
func TestHostedMCPMachineAvailabilityFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	session := f.connect(f.mcpToken, "Test Agent")
	f.toolsets("machines")

	isError, text := f.call(session, "machine_availability", map[string]any{"machine": "mcp-host", "mode": "keep-awake"})
	out := f.famJSON(text)
	if isError || out["outcome"] != "pending" || famDig(out, "machine", "id") != f.machine ||
		famDig(out, "availability", "desired_mode") != "keep_awake" || famDig(out, "availability", "desired_version") != float64(1) {
		t.Fatalf("machine_availability = %v %v", isError, out)
	}
	if !f.exists(`SELECT 1 FROM user_machines WHERE id=$1 AND availability_mode='keep_awake' AND availability_desired_version=1`, f.machine) {
		t.Fatal("availability mode/version not in db")
	}
}

// The read tools answer what the REST API answers the console user: same tunnel view, same domain rows,
// same sessions of the machine.
func TestHostedMCPReadsMatchRESTFamily(t *testing.T) {
	f := newMCPFixture(t, nil)
	f.famWire()
	session := f.connect(f.mcpToken, "Test Agent")

	tunnelID := "tun_mcpfamrd_" + f.suffix
	f.famTunnel(tunnelID, "read-tunnel")
	domainID := "wsd_mcpfamrd_" + f.suffix
	hostname := "read-" + f.suffix + ".example.test"
	f.famDomain(domainID, hostname)
	sessionID := "ses_mcpfamrd_" + f.suffix
	f.famSession(sessionID, "read-session")

	// tunnel_show is the tunnel view GET /v1/tunnels/{id} returns.
	isError, text := f.call(session, "tunnel_show", map[string]any{"tunnel": "read-tunnel"})
	toolTunnel := f.famJSON(text)
	status, rest := f.api(http.MethodGet, "/v1/tunnels/"+tunnelID, "", true, "")
	data, _ := rest["data"].(map[string]any)
	if isError || status != http.StatusOK || !reflect.DeepEqual(toolTunnel, data) {
		t.Fatalf("tunnel_show = %v %v, REST = %d %v", isError, toolTunnel, status, data)
	}

	// domain_list wraps the items of GET /v1/domains.
	isError, text = f.call(session, "domain_list", map[string]any{})
	toolDomains := famDig(f.famJSON(text), "data", "items")
	status, rest = f.api(http.MethodGet, "/v1/domains", "", true, "")
	restItems, _ := famDig(rest, "data", "items").([]any)
	if isError || status != http.StatusOK {
		t.Fatalf("domain_list = %v %q, REST status %d", isError, text, status)
	}
	pairs := func(items []any) map[string]string {
		out := map[string]string{}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				out[m["id"].(string)] = m["hostname"].(string)
			}
		}
		return out
	}
	toolItems, _ := toolDomains.([]any)
	if got := pairs(toolItems); !reflect.DeepEqual(got, pairs(restItems)) || got[domainID] != hostname {
		t.Fatalf("domain_list ids/hostnames = %v, REST = %v", got, pairs(restItems))
	}

	// session_list for one machine carries its sessions, as GET .../terminal-sessions does.
	isError, text = f.call(session, "session_list", map[string]any{"machine": "mcp-host"})
	out := f.famJSON(text)
	toolSessions, _ := famDig(out, "sessions").([]any)
	status, rest = f.api(http.MethodGet, "/v1/machines/"+f.machine+"/terminal-sessions?live=false", "", true, "")
	restSessions, _ := famDig(rest, "data", "items").([]any)
	names := func(items []any) map[string]string {
		out := map[string]string{}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				out[m["id"].(string)] = m["name"].(string)
			}
		}
		return out
	}
	if isError || status != http.StatusOK || famDig(out, "environment", "id") != f.machine ||
		names(toolSessions)[sessionID] != "read-session" || names(restSessions)[sessionID] != "read-session" {
		t.Fatalf("session_list = %v %v, REST = %d with %v", isError, out, status, names(restSessions))
	}
}
