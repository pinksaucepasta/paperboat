// Package mcpservers serves the MCP servers a caller may use (GET /v1/mcp-servers) and their tool allowlists. An MCP
// server is a tunnel with an mcp_servers row (migration 572): the tunnel engine owns access, routes, lifetime and plan
// limits; this package owns only the list view and the allowlist, which the publishing machine enforces on every
// tools/call (shared/mcpgate). Prior art: Cloudflare MCP server portals list every MCP server a user may reach in one
// place; Teleport MCP access keeps the per-tool allow rule next to the resource.
package mcpservers

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

var (
	ErrNotFound     = errors.New("MCP server not found")
	ErrForbidden    = errors.New("only someone who manages this MCP server can change it")
	ErrInvalid      = errors.New("MCP server request invalid")
	ErrPrecondition = errors.New("the MCP server changed since it was read")
)

const MaxPageLimit = 200

type Service struct {
	DB    *db.DB
	Audit *audit.Writer
	Now   func() time.Time
}

// visible is who may see (and so try to use) an MCP server: its owner, anyone who may manage the tunnel, and team
// members holding a use or manage grant on it. Every connection is still decided by the peer network's
// machine-service authority or the edge's browser-access authority; this only shapes the list.
const visible = `(t.account_id=$1 OR paperboat.tunnel_management_allowed($1,t.id) OR EXISTS(
 SELECT 1 FROM paperboat.team_resource_grants g JOIN paperboat.team_members m ON m.team_id=g.team_id AND m.account_id=$1 AND m.active
 WHERE g.resource_kind='tunnel' AND g.resource_id=t.id AND g.account_id=$1 AND g.active AND g.permission IN ('use','manage')))`

const selectServer = `SELECT t.id,t.name,t.account_id,t.created_by_host_id,t.access_mode,t.desired_state,t.summary_code,t.stable_endpoint,
 s.path,s.allowed_tools,coalesce(r.origin_address,''),paperboat.tunnel_management_allowed($1,t.id),t.generation,s.generation,t.created_at,greatest(t.updated_at,s.updated_at)
FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id
LEFT JOIN LATERAL (SELECT x.origin_address FROM paperboat.tunnel_routes x WHERE x.tunnel_id=t.id AND x.protocol='http'
 AND x.deleted_at IS NULL ORDER BY x.priority,x.id LIMIT 1) r ON true
WHERE t.deleted_at IS NULL AND ` + visible

func scan(row pgx.Row) (tunnelshared.MCPServer, error) {
	var out tunnelshared.MCPServer
	var endpoint, origin string
	var mcpGeneration int64
	err := row.Scan(&out.ID, &out.Name, &out.AccountID, &out.MachineID, &out.AccessMode, &out.DesiredState, &out.SummaryCode, &endpoint,
		&out.Path, &out.AllowedTools, &origin, &out.CanManage, &out.Generation, &mcpGeneration, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		return out, err
	}
	out.Schema, out.URL = tunnelshared.MCPServerSchema, endpoint+out.Path
	out.ETag = previewtunnelapi.ETag("tunnel", out.ID, out.Generation)
	if _, port, splitErr := net.SplitHostPort(origin); splitErr == nil {
		out.OriginPort, _ = strconv.Atoi(port)
	}
	return out, nil
}

// ListRequest filters GET /v1/mcp-servers; the workspace comes from the request context.
type ListRequest struct {
	Q, MachineID, Cursor string
	Limit                int
}

func (s *Service) List(ctx context.Context, actor string, request ListRequest) (tunnelshared.MCPServerPage, error) {
	if actor == "" || request.Limit < 1 || request.Limit > MaxPageLimit || len(request.Q) > 160 || len(request.MachineID) > 128 ||
		strings.ContainsAny(request.MachineID, " \t\r\n\x00") {
		return tunnelshared.MCPServerPage{}, ErrInvalid
	}
	after, afterID, err := decodeCursor(request.Cursor)
	if err != nil {
		return tunnelshared.MCPServerPage{}, err
	}
	team, personal := "", false
	if scope, ok := workspace.FromContext(ctx); ok {
		team, personal = scope.TeamID, scope.TeamID == ""
	}
	filter := ` AND ($2='' OR position(lower($2) in lower(t.id||' '||t.name))>0) AND ($3='' OR t.created_by_host_id=$3)
 AND ($4='' OR t.owner_team_id=$4 OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=$4 AND b.resource_kind='tunnel' AND b.resource_id=t.id AND b.active))
 AND (NOT $5 OR t.owner_team_id IS NULL)`
	args := []any{actor, request.Q, request.MachineID, team, personal}
	var total int
	if err := s.DB.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id WHERE t.deleted_at IS NULL AND `+visible+filter, args...).Scan(&total); err != nil {
		return tunnelshared.MCPServerPage{}, err
	}
	rows, err := s.DB.Pool().Query(ctx, selectServer+filter+` AND ($6::timestamptz IS NULL OR (t.created_at,t.id)<($6,$7)) ORDER BY t.created_at DESC,t.id DESC LIMIT $8`,
		append(args, after, afterID, request.Limit+1)...)
	if err != nil {
		return tunnelshared.MCPServerPage{}, err
	}
	defer rows.Close()
	page := tunnelshared.MCPServerPage{Items: []tunnelshared.MCPServer{}, Total: total}
	for rows.Next() {
		server, err := scan(rows)
		if err != nil {
			return tunnelshared.MCPServerPage{}, err
		}
		page.Items = append(page.Items, server)
	}
	if err := rows.Err(); err != nil {
		return tunnelshared.MCPServerPage{}, err
	}
	if len(page.Items) > request.Limit {
		page.Items = page.Items[:request.Limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return page, nil
}

func (s *Service) Get(ctx context.Context, actor, id string) (tunnelshared.MCPServer, error) {
	if actor == "" || id == "" || len(id) > 200 {
		return tunnelshared.MCPServer{}, ErrNotFound
	}
	server, err := scan(s.DB.Pool().QueryRow(ctx, selectServer+` AND t.id=$2`, actor, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return server, ErrNotFound
	}
	return server, err
}

// SetTools replaces an MCP server's allowlist (nil: every tool) when ifMatch is its current ETag, audits the change
// and wakes the publishing machine, which re-reads its tunnels (runtime engine tunnels) and enforces the new list.
func (s *Service) SetTools(ctx context.Context, actor, id, ifMatch string, tools []string) (tunnelshared.MCPServer, error) {
	if err := mcpgate.ValidTools(tools); err != nil {
		return tunnelshared.MCPServer{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	err := s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var manage bool
		var tunnelGeneration, mcpGeneration int64
		var machine string
		err := tx.QueryRow(ctx, `SELECT paperboat.tunnel_management_allowed($1,t.id),t.generation,s.generation,t.created_by_host_id
FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id WHERE t.id=$2 AND t.deleted_at IS NULL AND `+visible+` FOR UPDATE OF t, s`, actor, id).Scan(&manage, &tunnelGeneration, &mcpGeneration, &machine)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !manage {
			return ErrForbidden
		}
		// The tunnel's own ETag, so the same value also renames and deletes the server through /v1/tunnels.
		if ifMatch != previewtunnelapi.ETag("tunnel", id, tunnelGeneration) {
			return ErrPrecondition
		}
		if _, err := tx.Exec(ctx, `UPDATE paperboat.mcp_servers SET allowed_tools=$2,generation=generation+1,updated_at=now() WHERE tunnel_id=$1`, id, tools); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnels SET generation=generation+1,updated_at=now() WHERE id=$1`, id); err != nil {
			return err
		}
		metadata := map[string]any{"all_tools": tools == nil, "allowed_tools": len(tools)}
		if err := s.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, Result: audit.ResultSuccess,
			EventType: "mcp.tools_changed", ResourceType: "tunnel", ResourceID: id, IdempotencyKey: fmt.Sprintf("tools-%d", mcpGeneration+1), Metadata: metadata}); err != nil {
			return err
		}
		return machineevents.Publish(ctx, tx, []string{machine}, machineevents.TopicTunnels)
	})
	if err != nil {
		return tunnelshared.MCPServer{}, err
	}
	return s.Get(ctx, actor, id)
}

func encodeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(cursor string) (*time.Time, *string, error) {
	if cursor == "" {
		return nil, nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	at, id, found := strings.Cut(string(raw), "|")
	if err != nil || len(cursor) > 2048 || !found || id == "" {
		return nil, nil, ErrInvalid
	}
	parsed, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	return &parsed, &id, nil
}

// RecordToolCalls writes the tools/call audit events a machine reports for the MCP servers it publishes (who, which
// server, which tool, allowed or refused; never arguments or results). A malformed call refuses the batch; a call
// naming a server this machine does not publish (any more), or a caller who cannot see that server (any more), is
// skipped: the machine is trusted only for its own servers and their users.
func (s *Service) RecordToolCalls(ctx context.Context, accountID, machineID string, calls []runtimewire.MCPToolCall) error {
	now := s.now()
	for _, call := range calls {
		if call.EventID == "" || len(call.EventID) > 128 || call.ServerID == "" || len(call.ServerID) > 200 || call.PrincipalID == "" || len(call.PrincipalID) > 200 ||
			mcpgate.ValidTools([]string{call.Tool}) != nil || (call.Outcome != "allowed" && call.Outcome != "refused") ||
			call.At.Before(now.Add(-24*time.Hour)) || call.At.After(now.Add(5*time.Minute)) {
			return ErrInvalid
		}
	}
	return s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		for _, call := range calls {
			var ok bool
			// The caller must be someone the server is visible to, so a machine cannot attribute calls to strangers.
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.mcp_servers s JOIN paperboat.tunnels t ON t.id=s.tunnel_id
 WHERE s.tunnel_id=$2 AND t.created_by_host_id=$3 AND t.account_id=$4 AND t.deleted_at IS NULL AND `+visible+`)`, call.PrincipalID, call.ServerID, machineID, accountID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				// The server was deleted or moved, or the caller's account is gone, since the call: it cannot be
				// attributed to this machine any more. Refusing the batch would lose the other calls in it.
				continue
			}
			result, reason := audit.ResultSuccess, ""
			if call.Outcome == "refused" {
				result, reason = audit.ResultDenied, "tool_not_allowed"
			}
			if err := s.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: call.PrincipalID, ActorType: audit.ActorUser, Result: result, Reason: reason,
				EventType: "mcp.tool_call", ResourceType: "tunnel", ResourceID: call.ServerID, IdempotencyKey: call.EventID,
				Metadata: map[string]any{"tool": call.Tool, "machine_id": machineID, "called_at": call.At.UTC()}}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
