package mcpservers_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpservers"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// mcpFixture is an owner with two machines, a team member and an outsider, on an isolated test database.
type mcpFixture struct {
	t                                          *testing.T
	ctx                                        context.Context
	database                                   *db.DB
	repo                                       *tunnelv1.SQLRepository
	svc                                        *mcpservers.Service
	suffix                                     string
	owner, member, outsider, machine, machine2 string
	team                                       string
}

func newMCPFixture(t *testing.T) *mcpFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run MCP server PostgreSQL tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() }) // the first cleanup runs last: later cleanups still use database
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	repo, err := tunnelv1.NewRepository(database)
	if err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := &mcpFixture{t: t, ctx: ctx, database: database, repo: repo, suffix: suffix,
		svc:   &mcpservers.Service{DB: database, Audit: audit.NewWriter(database)},
		owner: "usr_mcp_owner_" + suffix, member: "usr_mcp_member_" + suffix, outsider: "usr_mcp_outsider_" + suffix,
		machine: "mch_mcp_a_" + suffix, machine2: "mch_mcp_b_" + suffix, team: "team_mcp_" + suffix}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, f.team)
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, f.team)
		for _, user := range []string{f.owner, f.member, f.outsider} {
			_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
		}
	})
	for _, user := range []string{f.owner, f.member, f.outsider} {
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	}
	for _, machine := range []string{f.machine, f.machine2} {
		key := sha256.Sum256([]byte(machine))
		f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,configured_capabilities)
VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,ARRAY['tunnel_host','preview_launch']::text[])`,
			machine, f.owner, "env_"+machine, base64.RawURLEncoding.EncodeToString(key[:]))
	}
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, f.team, f.owner, f.member)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 day')`, "team:"+f.team, f.team)
	return f
}

func (f *mcpFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.database.SQL().ExecContext(f.ctx, query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// publish creates an MCP server (a tunnel with an mcp block) on machine, serving loopback port.
func (f *mcpFixture) publish(name, mode, machine string, port int, tools []string) tunnelv1.MutationRecord {
	f.t.Helper()
	return f.create(name, mode, machine, port, &tunnelshared.MCP{Path: "/mcp", AllowedTools: tools})
}

func (f *mcpFixture) create(name, mode, machine string, port int, mcp *tunnelshared.MCP) tunnelv1.MutationRecord {
	f.t.Helper()
	id := "tun_mcp_" + name + "_" + f.suffix
	endpointID := testutil.EndpointID("mcp:" + id)
	result, err := f.repo.Create(f.ctx, tunnelv1.CreateRecord{
		OperationID: "op_" + id, TunnelID: id, StableEndpointID: endpointID,
		StableEndpoint: "https://" + testutil.EndpointLabel(endpointID) + ".tunnels.example.test",
		AccountID:      f.owner, Name: name + "-" + f.suffix, AccessMode: mode,
		Origin: tunnelv1.OriginRequest{Scheme: "http", Address: fmt.Sprintf("127.0.0.1:%d", port)}, MCP: mcp,
		IdempotencyKey: "create:" + id, RequestHash: sha256.Sum256([]byte("create:" + id)),
		ActorID: f.owner, AuditActorID: machine, ActorType: "host", HostID: machine,
		RequestID: "req_" + id, CorrelationID: "corr_" + id, SourceMachineID: machine, AuditEventID: "aud_" + id,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// share binds the tunnel to the fixture's team and grants the owner and the member use of it.
func (f *mcpFixture) share(tunnelID string) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, f.team, tunnelID, f.owner)
	f.exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true),($1,$4,'tunnel',$3,'use',1,true)`, f.team, f.member, tunnelID, f.owner)
}

func (f *mcpFixture) list(actor string) tunnelshared.MCPServerPage {
	f.t.Helper()
	page, err := f.svc.List(f.ctx, actor, mcpservers.ListRequest{Limit: 50})
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

func ids(page tunnelshared.MCPServerPage) []string {
	out := []string{}
	for _, item := range page.Items {
		out = append(out, item.ID)
	}
	slices.Sort(out)
	return out
}

func sorted(values ...string) []string {
	slices.Sort(values)
	return values
}

// reaches is whether actor holds a machine-service authority from this tunnel for the machine's loopback port.
func (f *mcpFixture) reaches(actor, machine string, port int, tunnelID string) bool {
	f.t.Helper()
	var n int
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.machine_service_authorities($1,$2,$3) WHERE source_kind='tunnel' AND source_id=$4`,
		actor, machine, port, tunnelID).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n > 0
}

type auditRow struct {
	key, actor, result, reason string
	metadata                   map[string]any
}

func (f *mcpFixture) audit(eventType, resourceID string) []auditRow {
	f.t.Helper()
	rows, err := f.database.SQL().QueryContext(f.ctx, `SELECT coalesce(idempotency_key,''),coalesce(actor_user_id,''),result,coalesce(reason,''),metadata::text
FROM paperboat.audit_events WHERE event_type=$1 AND resource_id=$2 ORDER BY created_at,id`, eventType, resourceID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var row auditRow
		var raw string
		if err := rows.Scan(&row.key, &row.actor, &row.result, &row.reason, &raw); err != nil {
			f.t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &row.metadata); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *mcpFixture) gate(machine string, port int) *nativeprivateaccess.MCPGate {
	f.t.Helper()
	resolver, err := nativeprivateaccess.NewSQLResolver(f.database)
	if err != nil {
		f.t.Fatal(err)
	}
	gate, err := resolver.MCPGateAt(f.ctx, machine, port)
	if err != nil {
		f.t.Fatal(err)
	}
	return gate
}

func (f *mcpFixture) transition(record tunnelv1.MutationRecord, state string) tunnelv1.MutationRecord {
	f.t.Helper()
	key := state + ":" + record.Tunnel.ID
	next, err := f.repo.Transition(f.ctx, tunnelv1.StateRecord{
		OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: record.Tunnel.ID, AccountID: f.owner,
		DesiredState: state, ExpectedGeneration: record.Tunnel.Generation, IdempotencyKey: key,
		RequestHash: sha256.Sum256([]byte(key)), ActorID: f.owner, AuditActorID: f.machine, ActorType: "host",
		RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: f.machine,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return next
}

func TestMCPServerPublishListStopDelete(t *testing.T) {
	f := newMCPFixture(t)
	server := f.publish("pub", tunnelv1.AccessPrivate, f.machine, 7101, nil)
	ordinary := f.create("plain", tunnelv1.AccessPrivate, f.machine, 3000, nil)

	page := f.list(f.owner)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != server.Tunnel.ID {
		t.Fatalf("owner's MCP servers = %v (total %d), want only %s", ids(page), page.Total, server.Tunnel.ID)
	}
	item := page.Items[0]
	if item.Schema != tunnelshared.MCPServerSchema || item.MachineID != f.machine || item.AccessMode != tunnelv1.AccessPrivate ||
		item.Path != "/mcp" || item.URL != server.Tunnel.StableEndpoint+"/mcp" || item.OriginPort != 7101 ||
		item.AllowedTools != nil || !item.CanManage || item.ETag == "" {
		t.Fatalf("listed MCP server = %+v", item)
	}
	got, err := f.svc.Get(f.ctx, f.owner, server.Tunnel.ID)
	if err != nil || got.ETag != item.ETag || got.ID != item.ID {
		t.Fatalf("Get = %+v, %v; want the listed server", got, err)
	}
	if _, err := f.svc.Get(f.ctx, f.owner, ordinary.Tunnel.ID); !errors.Is(err, mcpservers.ErrNotFound) {
		t.Fatalf("Get of an ordinary tunnel = %v, want ErrNotFound", err)
	}

	// The ordinary tunnel list never shows the MCP server (manageable_tunnel_ids), but still shows ordinary tunnels.
	tunnels, err := f.repo.List(f.ctx, f.owner, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, tunnel := range tunnels {
		listed = append(listed, tunnel.ID)
	}
	if !slices.Equal(listed, []string{ordinary.Tunnel.ID}) {
		t.Fatalf("tunnel list = %v, want only the ordinary tunnel %s", listed, ordinary.Tunnel.ID)
	}
	if n, err := f.repo.Count(f.ctx, f.owner); err != nil || n != 1 {
		t.Fatalf("tunnel count = %d, %v, want 1", n, err)
	}

	// Stopping keeps the server in its list (marked paused); deleting removes it everywhere.
	paused := f.transition(server, tunnelv1.DesiredPaused)
	if got, err := f.svc.Get(f.ctx, f.owner, server.Tunnel.ID); err != nil || got.DesiredState != tunnelv1.DesiredPaused {
		t.Fatalf("paused MCP server = %+v, %v", got, err)
	}
	f.transition(paused, tunnelv1.DesiredDeleted)
	if page := f.list(f.owner); len(page.Items) != 0 || page.Total != 0 {
		t.Fatalf("deleted MCP server still listed: %v", ids(page))
	}
	if _, err := f.svc.Get(f.ctx, f.owner, server.Tunnel.ID); !errors.Is(err, mcpservers.ErrNotFound) {
		t.Fatalf("Get of a deleted MCP server = %v, want ErrNotFound", err)
	}
	if gate := f.gate(f.machine, 7101); gate != nil {
		t.Fatalf("a deleted MCP server still gates its port: %+v", gate)
	}
}

func TestMCPServerVisibilityAndMachineServiceAuthority(t *testing.T) {
	f := newMCPFixture(t)
	private := f.publish("private", tunnelv1.AccessPrivate, f.machine, 7101, nil)
	shared := f.publish("shared", tunnelv1.AccessTeam, f.machine, 7102, nil)
	f.share(shared.Tunnel.ID)

	if got, want := ids(f.list(f.owner)), sorted(private.Tunnel.ID, shared.Tunnel.ID); !slices.Equal(got, want) {
		t.Fatalf("owner sees %v, want %v", got, want)
	}
	if got, want := ids(f.list(f.member)), []string{shared.Tunnel.ID}; !slices.Equal(got, want) {
		t.Fatalf("team member sees %v, want %v", got, want)
	}
	if got := ids(f.list(f.outsider)); len(got) != 0 {
		t.Fatalf("a non-member sees %v", got)
	}
	memberView, err := f.svc.Get(f.ctx, f.member, shared.Tunnel.ID)
	if err != nil || memberView.CanManage || memberView.OriginPort != 7102 {
		t.Fatalf("member's Get = %+v, %v; want a server it may use but not manage", memberView, err)
	}
	for actor, id := range map[string]string{f.member: private.Tunnel.ID, f.outsider: shared.Tunnel.ID} {
		if _, err := f.svc.Get(f.ctx, actor, id); !errors.Is(err, mcpservers.ErrNotFound) {
			t.Fatalf("Get(%s, %s) = %v, want ErrNotFound", actor, id, err)
		}
	}

	// The machine-service authority (what pb mcp connect needs) follows the same lines.
	for _, want := range []struct {
		actor, tunnel string
		port          int
		allowed       bool
	}{
		{f.owner, private.Tunnel.ID, 7101, true},
		{f.member, private.Tunnel.ID, 7101, false},
		{f.outsider, private.Tunnel.ID, 7101, false},
		{f.owner, shared.Tunnel.ID, 7102, true},
		{f.member, shared.Tunnel.ID, 7102, true},
		{f.outsider, shared.Tunnel.ID, 7102, false},
		{f.member, shared.Tunnel.ID, 7103, false}, // another port of the same machine
	} {
		if got := f.reaches(want.actor, f.machine, want.port, want.tunnel); got != want.allowed {
			t.Errorf("authority of %s to port %d from %s = %v, want %v", want.actor, want.port, want.tunnel, got, want.allowed)
		}
	}
	f.exec(`UPDATE paperboat.team_resource_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND account_id=$2`, f.team, f.member)
	if f.reaches(f.member, f.machine, 7102, shared.Tunnel.ID) {
		t.Error("a revoked grant still gives the member an authority")
	}
	if got := ids(f.list(f.member)); len(got) != 0 {
		t.Errorf("a revoked grant still lists %v", got)
	}
}

func TestMCPServerSetToolsETagAuditAndGate(t *testing.T) {
	f := newMCPFixture(t)
	server := f.publish("tools", tunnelv1.AccessTeam, f.machine, 7101, nil)
	f.share(server.Tunnel.ID)
	id := server.Tunnel.ID

	first, err := f.svc.Get(f.ctx, f.owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetTools(f.ctx, f.owner, id, `"stale"`, []string{"a"}); !errors.Is(err, mcpservers.ErrPrecondition) {
		t.Fatalf("stale ETag: %v, want ErrPrecondition", err)
	}
	if _, err := f.svc.SetTools(f.ctx, f.member, id, first.ETag, []string{"a"}); !errors.Is(err, mcpservers.ErrForbidden) {
		t.Fatalf("member with use only: %v, want ErrForbidden", err)
	}
	if _, err := f.svc.SetTools(f.ctx, f.outsider, id, first.ETag, []string{"a"}); !errors.Is(err, mcpservers.ErrNotFound) {
		t.Fatalf("non-member: %v, want ErrNotFound", err)
	}
	for _, tools := range [][]string{{"has space"}, {""}, {"dup", "dup"}} {
		if _, err := f.svc.SetTools(f.ctx, f.owner, id, first.ETag, tools); !errors.Is(err, mcpservers.ErrInvalid) {
			t.Fatalf("tools %q: %v, want ErrInvalid", tools, err)
		}
	}
	if rows := f.audit("mcp.tools_changed", id); len(rows) != 0 {
		t.Fatalf("refused changes wrote %d audit events", len(rows))
	}
	if gate := f.gate(f.machine, 7101); gate == nil || gate.ServerID != id || gate.AllowedTools != nil {
		t.Fatalf("initial gate = %+v, want every tool", gate)
	}
	if gate := f.gate(f.machine, 7999); gate != nil {
		t.Fatalf("gate for a port no MCP server publishes = %+v", gate)
	}

	listed, err := f.svc.SetTools(f.ctx, f.owner, id, first.ETag, []string{"search", "fetch"})
	if err != nil || !slices.Equal(listed.AllowedTools, []string{"search", "fetch"}) || listed.ETag == first.ETag {
		t.Fatalf("SetTools = %+v, %v; want the new list and a new ETag", listed, err)
	}
	if _, err := f.svc.SetTools(f.ctx, f.owner, id, first.ETag, []string{"x"}); !errors.Is(err, mcpservers.ErrPrecondition) {
		t.Fatalf("replayed ETag: %v, want ErrPrecondition", err)
	}
	if gate := f.gate(f.machine, 7101); gate == nil || !slices.Equal(gate.AllowedTools, []string{"search", "fetch"}) {
		t.Fatalf("gate after SetTools = %+v", gate)
	}

	// Two MCP servers on one port: a tool passes only when every one of them allows it.
	other := f.publish("tools2", tunnelv1.AccessPrivate, f.machine, 7101, []string{"fetch", "write"})
	if gate := f.gate(f.machine, 7101); gate == nil || gate.ServerID != id || !slices.Equal(gate.AllowedTools, []string{"fetch"}) {
		t.Fatalf("gate of two servers on one port = %+v, want the intersection [fetch]", gate)
	}

	// nil lets everything through, [] nothing; the intersection with a nil server is the other's list.
	all, err := f.svc.SetTools(f.ctx, f.owner, id, listed.ETag, nil)
	if err != nil || all.AllowedTools != nil {
		t.Fatalf("SetTools(nil) = %+v, %v; want every tool", all, err)
	}
	if gate := f.gate(f.machine, 7101); gate == nil || !slices.Equal(gate.AllowedTools, []string{"fetch", "write"}) {
		t.Fatalf("gate with one unrestricted server = %+v, want [fetch write]", gate)
	}
	if _, err := f.svc.Get(f.ctx, f.owner, other.Tunnel.ID); err != nil {
		t.Fatal(err)
	}
	f.transition(other, tunnelv1.DesiredDeleted)
	none, err := f.svc.SetTools(f.ctx, f.owner, id, all.ETag, []string{})
	if err != nil || none.AllowedTools == nil || len(none.AllowedTools) != 0 {
		t.Fatalf("SetTools([]) = %+v, %v; want an empty, non-nil list", none, err)
	}
	if gate := f.gate(f.machine, 7101); gate == nil || gate.AllowedTools == nil || len(gate.AllowedTools) != 0 {
		t.Fatalf("gate with no tools = %+v, want an empty, non-nil list", gate)
	}

	rows := f.audit("mcp.tools_changed", id)
	if len(rows) != 3 {
		t.Fatalf("%d mcp.tools_changed events, want 3 (list, nil, [])", len(rows))
	}
	for i, row := range rows {
		if row.actor != f.owner || row.result != audit.ResultSuccess {
			t.Errorf("event %d = %+v, want a success by the owner", i, row)
		}
	}
	if rows[0].metadata["all_tools"] != false || rows[0].metadata["allowed_tools"] != float64(2) || rows[1].metadata["all_tools"] != true || rows[2].metadata["allowed_tools"] != float64(0) {
		t.Errorf("event metadata = %v / %v / %v", rows[0].metadata, rows[1].metadata, rows[2].metadata)
	}
}

func TestMCPServerToolCallAudit(t *testing.T) {
	f := newMCPFixture(t)
	server := f.publish("calls", tunnelv1.AccessPrivate, f.machine, 7101, nil)
	foreign := f.publish("foreign", tunnelv1.AccessPrivate, f.machine2, 7103, nil)
	f.share(server.Tunnel.ID) // the member's calls are recorded only while the server is visible to them
	f.share(foreign.Tunnel.ID)
	now := time.Now().UTC()
	call := func(event, serverID, tool, outcome string) runtimewire.MCPToolCall {
		return runtimewire.MCPToolCall{EventID: event + "_" + f.suffix, ServerID: serverID, PrincipalID: f.member, Tool: tool, Outcome: outcome, At: now}
	}
	key := func(event string) string { return event + "_" + f.suffix }
	id := server.Tunnel.ID

	batch := []runtimewire.MCPToolCall{call("evt_ok", id, "search", "allowed"), call("evt_no", id, "drop_table", "refused")}
	if err := f.svc.RecordToolCalls(f.ctx, f.owner, f.machine, batch); err != nil {
		t.Fatal(err)
	}
	rows := f.audit("mcp.tool_call", id)
	byKey := map[string]auditRow{}
	for _, row := range rows {
		byKey[row.key] = row
	}
	allowed, refused := byKey[key("evt_ok")], byKey[key("evt_no")]
	if len(rows) != 2 || allowed.result != audit.ResultSuccess || allowed.reason != "" || allowed.actor != f.member || allowed.metadata["tool"] != "search" || allowed.metadata["machine_id"] != f.machine {
		t.Fatalf("allowed call audit = %+v (of %d rows)", allowed, len(rows))
	}
	if refused.result != audit.ResultDenied || refused.reason != "tool_not_allowed" || refused.actor != f.member || refused.metadata["tool"] != "drop_table" {
		t.Fatalf("refused call audit = %+v", refused)
	}
	for _, row := range rows { // never arguments or results
		for name := range row.metadata {
			if !slices.Contains([]string{"tool", "machine_id", "called_at", "request_id"}, name) {
				t.Errorf("audit metadata %q stored with a tool call", name)
			}
		}
	}

	// Replaying the upload (the machine retries) writes nothing twice.
	if err := f.svc.RecordToolCalls(f.ctx, f.owner, f.machine, batch); err != nil {
		t.Fatal(err)
	}
	if n := len(f.audit("mcp.tool_call", id)); n != 2 {
		t.Fatalf("replay left %d events, want 2", n)
	}

	// A malformed call refuses the whole batch: not even its valid calls are written.
	valid := call("evt_valid_in_bad_batch", id, "search", "allowed")
	for name, bad := range map[string]runtimewire.MCPToolCall{
		"no event id":  {ServerID: id, PrincipalID: f.member, Tool: "search", Outcome: "allowed", At: now},
		"bad tool":     call("evt_bad_tool", id, "has space", "allowed"),
		"no tool":      call("evt_no_tool", id, "", "allowed"),
		"bad outcome":  call("evt_bad_outcome", id, "search", "maybe"),
		"no principal": {EventID: "evt_nop_" + f.suffix, ServerID: id, Tool: "search", Outcome: "allowed", At: now},
		"too old":      {EventID: "evt_old_" + f.suffix, ServerID: id, PrincipalID: f.member, Tool: "search", Outcome: "allowed", At: now.Add(-48 * time.Hour)},
		"from future":  {EventID: "evt_future_" + f.suffix, ServerID: id, PrincipalID: f.member, Tool: "search", Outcome: "allowed", At: now.Add(time.Hour)},
	} {
		if err := f.svc.RecordToolCalls(f.ctx, f.owner, f.machine, []runtimewire.MCPToolCall{valid, bad}); !errors.Is(err, mcpservers.ErrInvalid) {
			t.Errorf("%s: RecordToolCalls = %v, want ErrInvalid", name, err)
		}
	}
	if n := len(f.audit("mcp.tool_call", id)); n != 2 {
		t.Fatalf("a refused batch wrote events: %d rows, want 2", n)
	}

	// A call for a server another machine publishes, or from a caller who is gone, is skipped; the rest is written.
	gone := call("evt_gone", foreign.Tunnel.ID, "search", "allowed")
	own := call("evt_own", foreign.Tunnel.ID, "search", "allowed")
	gone.ServerID, own.ServerID = id, foreign.Tunnel.ID // id is published by machine, not machine2
	noUser := call("evt_no_user", foreign.Tunnel.ID, "search", "allowed")
	noUser.PrincipalID = "usr_gone_" + f.suffix
	stranger := call("evt_stranger", foreign.Tunnel.ID, "search", "allowed")
	stranger.PrincipalID = f.outsider // a real user the server is not visible to
	if err := f.svc.RecordToolCalls(f.ctx, f.owner, f.machine2, []runtimewire.MCPToolCall{gone, noUser, stranger, own}); err != nil {
		t.Fatalf("a batch with calls it cannot attribute: %v", err)
	}
	if rows := f.audit("mcp.tool_call", id); len(rows) != 2 {
		t.Fatalf("machine2 wrote an event for a server machine publishes: %d rows, want 2", len(rows))
	}
	if rows := f.audit("mcp.tool_call", foreign.Tunnel.ID); len(rows) != 1 || rows[0].key != key("evt_own") {
		t.Fatalf("the attributable call was not the only one written: %+v", rows)
	}
}
