package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// ErrNotFound means the authorization does not exist for this account, or has ended.
var ErrNotFound = errors.New("not found")

// Client is one active authorization (an AI agent the person connected), as the console lists it.
type Client struct {
	ID             string
	ClientID       string
	ClientName     *string
	ConnectedAt    time.Time
	LastUsedAt     time.Time
	WriteToolsets  []string
	WriteUpdatedAt *time.Time
	// NeedsApproval: the agent gets nothing before its person approves it (Approve).
	NeedsApproval bool
}

const clientColumns = `consent_id, client_id, client_name, created_at, last_used_at, write_toolsets, write_updated_at, ` + waitsSQL

// List returns a page of the account's active authorizations, newest first (not revoked and younger than MaxAge), and
// how many there are.
func (a *Authorizer) List(ctx context.Context, userID string, limit, offset int) ([]Client, int, error) {
	clients := []Client{}
	total := 0
	err := a.DB.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		clients = clients[:0]
		const active = ` FROM paperboat.mcp_authorizations a WHERE user_id=$1 AND revoked_at IS NULL AND created_at > $2`
		since := a.now().Add(-a.MaxAge)
		if err := tx.QueryRow(ctx, `SELECT count(*)`+active, userID, since).Scan(&total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+clientColumns+active+` ORDER BY created_at DESC, consent_id LIMIT $3 OFFSET $4`, userID, since, limit, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c Client
			if err := rows.Scan(&c.ID, &c.ClientID, &c.ClientName, &c.ConnectedAt, &c.LastUsedAt, &c.WriteToolsets, &c.WriteUpdatedAt, &c.NeedsApproval); err != nil {
				return err
			}
			if c.WriteToolsets == nil {
				c.WriteToolsets = []string{}
			}
			clients = append(clients, c)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list the account's MCP authorizations: %w", err)
	}
	return clients, total, nil
}

// activeClientTx reads and locks the account's active authorization id.
func (a *Authorizer) activeClientTx(ctx context.Context, tx *db.Tx, userID, id string) (Client, string, error) {
	var subject string
	row := tx.QueryRow(ctx, `SELECT `+clientColumns+`, subject FROM paperboat.mcp_authorizations a
 WHERE consent_id=$1 AND user_id=$2 AND revoked_at IS NULL AND created_at > $3 FOR UPDATE`, id, userID, a.now().Add(-a.MaxAge))
	var c Client
	err := row.Scan(&c.ID, &c.ClientID, &c.ClientName, &c.ConnectedAt, &c.LastUsedAt, &c.WriteToolsets, &c.WriteUpdatedAt, &c.NeedsApproval, &subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return Client{}, "", ErrNotFound
	}
	if c.WriteToolsets == nil {
		c.WriteToolsets = []string{}
	}
	return c, subject, err
}

func clientDetails(c Client, extra map[string]any) map[string]any {
	details := map[string]any{"authorization_id": c.ID, "client_id": c.ClientID}
	if c.ClientName != nil {
		details["client_name"] = *c.ClientName
	}
	for k, v := range extra {
		details[k] = v
	}
	return details
}

// SetWriteToolsets replaces the toolsets whose write tools the agent may call (empty: read only). The caller has
// checked the names against the catalog and that the request came from the person's browser session; this stores
// them, audits the change, and applies to the agent's next call.
func (a *Authorizer) SetWriteToolsets(ctx context.Context, userID, id string, toolsets []string) (Client, error) {
	toolsets = append([]string{}, slices.Compact(slices.Sorted(slices.Values(toolsets)))...) // none is an empty list, never NULL
	var out Client
	err := a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		c, _, err := a.activeClientTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		out = c
		if slices.Equal(c.WriteToolsets, toolsets) {
			return nil
		}
		now := a.now()
		if _, err := tx.Exec(ctx, `UPDATE paperboat.mcp_authorizations SET write_toolsets=$2, write_updated_at=$3 WHERE consent_id=$1`, id, toolsets, now); err != nil {
			return fmt.Errorf("store the MCP write toolsets: %w", err)
		}
		gained, lost := diff(toolsets, c.WriteToolsets), diff(c.WriteToolsets, toolsets)
		out.WriteToolsets, out.WriteUpdatedAt = toolsets, &now
		return a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "agent.permissions_changed",
			ResourceType: "user", ResourceID: userID, Metadata: clientDetails(c, map[string]any{"toolsets": toolsets, "gained": gained, "lost": lost})})
	})
	if err != nil {
		return Client{}, err
	}
	if out.WriteToolsets == nil {
		out.WriteToolsets = []string{}
	}
	return out, nil
}

// Approve is the person's word for an agent that waits (waitsSQL). The caller has checked that the request came from their
// browser session; an account that a company's sign-in made has nobody's word yet (emailpolicy.ConfirmFirstError).
func (a *Authorizer) Approve(ctx context.Context, userID, id string) (out Client, err error) {
	err = a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if out, _, err = a.activeClientTx(ctx, tx, userID, id); err != nil || !out.NeedsApproval {
			return err
		}
		if err = emailpolicy.ConfirmedTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE paperboat.mcp_authorizations SET approved_at=$2 WHERE consent_id=$1`, id, a.now()); err != nil {
			return fmt.Errorf("approve the AI agent: %w", err)
		}
		if _, err = tx.Exec(ctx, approveForTeamsSQL, id, userID); err != nil {
			return fmt.Errorf("approve the AI agent for its person's teams: %w", err)
		}
		out.NeedsApproval = false
		return a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "agent.confirmed",
			ResourceType: "user", ResourceID: userID, IdempotencyKey: "agent.confirmed:" + id, Metadata: clientDetails(out, nil)})
	})
	return out, err
}

func diff(a, b []string) []string {
	out := []string{}
	for _, s := range a {
		if !slices.Contains(b, s) {
			out = append(out, s)
		}
	}
	return out
}

// Disconnect ends the authorization at once: the agent's next call is refused, then WorkOS revokes its refresh
// tokens. WorkOS revokes per user and client, so every other active authorization the person has of the same client
// ends with it (see migration 650).
func (a *Authorizer) Disconnect(ctx context.Context, userID, id string) (Client, error) {
	var out Client
	var subject string
	err := a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		c, sub, err := a.activeClientTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		out, subject = c, sub
		now := a.now()
		rows, err := tx.Query(ctx, `UPDATE paperboat.mcp_authorizations SET revoked_at=$4
 WHERE user_id=$1 AND subject=$2 AND client_id=$3 AND revoked_at IS NULL RETURNING consent_id, client_name`, userID, sub, c.ClientID, now)
		if err != nil {
			return fmt.Errorf("end the MCP authorizations of the client: %w", err)
		}
		type ended struct {
			id   string
			name *string
		}
		var all []ended
		for rows.Next() {
			var e ended
			if err := rows.Scan(&e.id, &e.name); err != nil {
				rows.Close()
				return err
			}
			all = append(all, e)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, e := range all {
			reason := "client_disconnected"
			if e.id != id {
				reason = "same_client"
			}
			ec := Client{ID: e.id, ClientID: c.ClientID, ClientName: e.name}
			if err := a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "agent.disconnected",
				ResourceType: "user", ResourceID: userID, IdempotencyKey: "agent.disconnected:" + e.id,
				Metadata: clientDetails(ec, map[string]any{"reason": reason})}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Client{}, err
	}
	a.revokeAtProvider(ctx, subject, out.ClientID)
	return out, nil
}

// CleanClientName is the name a client chose, printable, on one line and bounded.
func CleanClientName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsGraphic(r) {
			return r
		}
		return -1
	}, mcpcatalog.Clean(name))
	name = strings.TrimSpace(name)
	if runes := []rune(name); len(runes) > 128 {
		name = strings.TrimSpace(string(runes[:128]))
	}
	return name
}

// ToolCall is what the activity log keeps of one tool call, hosted or run by `pb mcp` on the person's machine: which
// tool, for which authorization and client, how it ended and how long it took. Never the arguments or the output
// (Teleport audits every call the same way: teleport lib/srv/mcp/audit.go).
type ToolCall struct {
	// ConsentID is the hosted authorization; empty for a call `pb mcp` ran locally.
	ConsentID  string
	ClientName string
	// TokenName is the API token a hosted agent used instead of signing in.
	TokenName string
	Tool      string
	// Source is "hosted" or "local".
	Source string
	// Outcome is ok, error, denied or timeout. A denied call is refused by Reason, a stable code.
	Outcome    string
	Reason     string
	DurationMS int64
	// MachineID and TerminalSessionID name the terminal a local call read or typed into, as the caller reported them.
	MachineID, TerminalSessionID string
}

// RecordToolCall audits one tool call under the person's own activity (area "agents").
func (a *Authorizer) RecordToolCall(ctx context.Context, userID string, c ToolCall) error {
	details := map[string]any{"tool": c.Tool, "outcome": c.Outcome, "duration_ms": c.DurationMS, "source": c.Source}
	if name := CleanClientName(c.ClientName); name != "" {
		details["client_name"] = name
	}
	if c.TokenName != "" {
		details["api_token"] = c.TokenName
	}
	if c.TerminalSessionID != "" {
		details["machine_id"], details["terminal_session_id"] = c.MachineID, c.TerminalSessionID
	}
	if c.ConsentID != "" {
		details["authorization_id"] = c.ConsentID
	}
	event := audit.Event{ActorUserID: userID, ActorType: audit.ActorAgent, ActorTokenID: c.ConsentID, EventType: "agent.tool_called", ResourceType: "user", ResourceID: userID, Metadata: details}
	if c.Outcome == "denied" {
		event.Result, event.Reason = audit.ResultDenied, c.Reason
	}
	return a.Audit.Write(ctx, event)
}
