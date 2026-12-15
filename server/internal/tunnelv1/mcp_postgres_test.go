package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func TestMCPValidateRefusals(t *testing.T) {
	loopback := OriginRequest{Scheme: "http", Address: "127.0.0.1:3000"}
	override := "example.test"
	manyTools := make([]string, 257)
	for i := range manyTools {
		manyTools[i] = fmt.Sprintf("tool%d", i)
	}
	for name, tc := range map[string]struct {
		server *tunnelshared.MCP
		mode   string
		origin OriginRequest
		ok     bool
	}{
		"no mcp block is an ordinary tunnel":     {nil, AccessPublic, OriginRequest{Scheme: "https", Address: "example.test:443"}, true},
		"private on 127.0.0.1":                   {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, loopback, true},
		"team on [::1]":                          {&tunnelshared.MCP{Path: "/", AllowedTools: []string{"a"}}, AccessTeam, OriginRequest{Scheme: "http", Address: "[::1]:3000"}, true},
		"no tools allowed":                       {&tunnelshared.MCP{Path: "/mcp", AllowedTools: []string{}}, AccessPrivate, loopback, true},
		"public access":                          {&tunnelshared.MCP{Path: "/mcp"}, AccessPublic, loopback, false},
		"origin on another host":                 {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, OriginRequest{Scheme: "http", Address: "10.0.0.5:3000"}, false},
		"origin by name":                         {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, OriginRequest{Scheme: "http", Address: "localhost:3000"}, false},
		"https origin":                           {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, OriginRequest{Scheme: "https", Address: "127.0.0.1:3000"}, false},
		"tcp origin":                             {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, OriginRequest{Scheme: "tcp", Address: "127.0.0.1:3000"}, false},
		"origin without a port":                  {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, OriginRequest{Scheme: "http", Address: "127.0.0.1"}, false},
		"host override":                          {&tunnelshared.MCP{Path: "/mcp"}, AccessPrivate, OriginRequest{Scheme: "http", Address: "127.0.0.1:3000", HostOverride: &override}, false},
		"path without a leading slash":           {&tunnelshared.MCP{Path: "mcp"}, AccessPrivate, loopback, false},
		"empty path":                             {&tunnelshared.MCP{Path: ""}, AccessPrivate, loopback, false},
		"path with a space":                      {&tunnelshared.MCP{Path: "/a b"}, AccessPrivate, loopback, false},
		"path with a query":                      {&tunnelshared.MCP{Path: "/mcp?x=1"}, AccessPrivate, loopback, false},
		"path with a repeated slash":             {&tunnelshared.MCP{Path: "/a//b"}, AccessPrivate, loopback, true}, // '/' is a path character
		"path too long":                          {&tunnelshared.MCP{Path: "/" + strings.Repeat("a", 256)}, AccessPrivate, loopback, false},
		"tool name with a space":                 {&tunnelshared.MCP{Path: "/mcp", AllowedTools: []string{"two words"}}, AccessPrivate, loopback, false},
		"empty tool name":                        {&tunnelshared.MCP{Path: "/mcp", AllowedTools: []string{""}}, AccessPrivate, loopback, false},
		"duplicate tool names":                   {&tunnelshared.MCP{Path: "/mcp", AllowedTools: []string{"a", "a"}}, AccessPrivate, loopback, false},
		"non-ASCII tool name":                    {&tunnelshared.MCP{Path: "/mcp", AllowedTools: []string{"café"}}, AccessPrivate, loopback, false},
		"more tools than an allowlist may carry": {&tunnelshared.MCP{Path: "/mcp", AllowedTools: manyTools}, AccessPrivate, loopback, false},
	} {
		err := validateMCP(tc.server, tc.mode, tc.origin)
		if tc.ok && err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
		if !tc.ok && !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: error = %v, want ErrInvalidInput", name, err)
		}
	}
}

// mcpCreateRecord is a private or team tunnel create on the fixture's primary machine; mcp nil makes it an ordinary tunnel.
func mcpCreateRecord(f *trk07PostgresFixture, name, mode string, port int, mcp *tunnelshared.MCP) CreateRecord {
	accountID, hostID := f.accounts[0], "mch_trk07_primary_"+f.suffix
	id := "tun_mcp_" + name + "_" + f.suffix
	endpointID := testutil.EndpointID("mcp-tunnelv1:" + id)
	return CreateRecord{
		OperationID: "op_" + id, TunnelID: id, StableEndpointID: endpointID,
		StableEndpoint: "https://" + testutil.EndpointLabel(endpointID) + ".tunnels.example.test",
		AccountID:      accountID, Name: name + "-" + f.suffix, AccessMode: mode,
		Origin: OriginRequest{Scheme: "http", Address: fmt.Sprintf("127.0.0.1:%d", port)}, MCP: mcp,
		IdempotencyKey: "create:" + id, RequestHash: sha256.Sum256([]byte("create:" + id)),
		ActorID: accountID, AuditActorID: hostID, ActorType: "host", HostID: hostID,
		RequestID: "req_" + id, CorrelationID: "corr_" + id, SourceMachineID: hostID, AuditEventID: "aud_" + id,
	}
}

func TestMCPPatchToPublicRefusedOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	hostID := "mch_trk07_primary_" + f.suffix
	server, err := f.repository.Create(ctx, mcpCreateRecord(f, "patchmcp", AccessPrivate, 7301, &tunnelshared.MCP{Path: "/mcp"}))
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.mcp_servers WHERE tunnel_id=$1 AND path='/mcp' AND allowed_tools IS NULL AND generation=1`, server.Tunnel.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("create wrote %d mcp_servers rows, %v; want 1", rows, err)
	}
	patch := func(mode, label string) error {
		_, err := f.repository.Patch(ctx, PatchRecord{
			OperationID: "op_patch_" + label + "_" + f.suffix, AuditEventID: "aud_patch_" + label + "_" + f.suffix,
			TunnelID: server.Tunnel.ID, AccountID: f.accounts[0], AccessMode: &mode, ExpectedGeneration: server.Tunnel.Generation,
			IdempotencyKey: "patch:" + label + f.suffix, RequestHash: sha256.Sum256([]byte("patch:" + label + f.suffix)),
			ActorID: f.accounts[0], AuditActorID: hostID, ActorType: "host", RequestID: "req_patch_" + label + f.suffix,
			CorrelationID: "corr_patch_" + label + f.suffix, SourceMachineID: hostID, Now: f.now,
		})
		return err
	}
	if err := patch(AccessPublic, "public"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("patching an MCP server to public: %v, want ErrInvalidInput", err)
	}
	var mode string
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT access_mode FROM paperboat.tunnels WHERE id=$1`, server.Tunnel.ID).Scan(&mode); err != nil || mode != AccessPrivate {
		t.Fatalf("the refused patch changed the access mode to %q, %v", mode, err)
	}
	if err := patch(AccessTeam, "team"); err != nil {
		t.Fatalf("patching an MCP server to team: %v", err)
	}
}

func TestMCPCountsAgainstTunnelPlanLimitOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	limits := config.Default().Billing.Limits
	limits.Publications.Free = 1
	planlimits.Configure(limits, "")
	t.Cleanup(func() { planlimits.Configure(config.Default().Billing.Limits, "") })
	// Only a publication on a live machine counts.
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET online=true WHERE id=$1`, "mch_trk07_primary_"+f.suffix); err != nil {
		t.Fatal(err)
	}
	reached := func(label string, err error) {
		t.Helper()
		var limit *planlimits.LimitError
		if !errors.Is(err, planlimits.ErrLimitReached) || !errors.As(err, &limit) || limit.Kind != planlimits.Publications || limit.Limit != 1 {
			t.Fatalf("%s: error = %v, want the publication limit of 1", label, err)
		}
	}

	server, err := f.repository.Create(ctx, mcpCreateRecord(f, "first", AccessPrivate, 7401, &tunnelshared.MCP{Path: "/mcp"}))
	if err != nil {
		t.Fatalf("the first MCP server within the limit: %v", err)
	}
	_, err = f.repository.Create(ctx, mcpCreateRecord(f, "second", AccessPrivate, 7402, &tunnelshared.MCP{Path: "/mcp"}))
	reached("a second MCP server", err)
	// An ordinary tunnel is refused the same way: the MCP server counts as one.
	_, err = f.repository.Create(ctx, mcpCreateRecord(f, "plain", AccessPrivate, 7403, nil))
	reached("an ordinary tunnel beside the MCP server", err)
	var rows int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.mcp_servers WHERE tunnel_id=$1`, "tun_mcp_second_"+f.suffix).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a refused create left %d mcp_servers rows, %v", rows, err)
	}

	// Deleting the MCP server frees its place.
	hostID := "mch_trk07_primary_" + f.suffix
	if _, err := f.repository.Transition(ctx, StateRecord{
		OperationID: "op_del_" + f.suffix, AuditEventID: "aud_del_" + f.suffix, TunnelID: server.Tunnel.ID, AccountID: f.accounts[0],
		DesiredState: DesiredDeleted, ExpectedGeneration: server.Tunnel.Generation, IdempotencyKey: "del:" + f.suffix,
		RequestHash: sha256.Sum256([]byte("del:" + f.suffix)), ActorID: f.accounts[0], AuditActorID: hostID, ActorType: "host",
		RequestID: "req_del_" + f.suffix, CorrelationID: "corr_del_" + f.suffix, SourceMachineID: hostID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repository.Create(ctx, mcpCreateRecord(f, "third", AccessPrivate, 7404, &tunnelshared.MCP{Path: "/mcp"})); err != nil {
		t.Fatalf("an MCP server after the first was deleted: %v", err)
	}
}
