package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Approvals: a risky hosted tool call (catalog destructive or open-world) runs only after the person approved that
// exact call in the console. The agent asks by calling; the first call creates a pending approval and is refused with
// a link; the person opens it in their browser session and approves; the agent calls again with the same arguments
// and the approval is used up (Tailscale Aperture's approval link; NetBird's per-call consent: netbird
// management/internals/modules/mcpapi/broker.go). The approval is bound to the authorization, the tool and the
// arguments (sha256 of their canonical JSON), so another agent, tool or argument needs its own.

// ErrApprovalState means the approval is not pending (already decided, used or expired) or its authorization ended.
var ErrApprovalState = errors.New("the approval is no longer pending")

// ErrTooManyApprovals means the account already has MaxPendingApprovals waiting approvals.
var ErrTooManyApprovals = errors.New("too many approvals are waiting")

// maxApprovalArguments bounds the stored arguments of one approval (the column's check).
const maxApprovalArguments = 64 << 10

// approvalRetention bounds how long decided and expired approvals stay: older rows are deleted when the account asks
// for its next approval.
const approvalRetention = 24 * time.Hour

// Approval is one risky call waiting for, or carrying, the person's decision.
type Approval struct {
	ID, ConsentID, ClientID, Tool string
	Arguments                     json.RawMessage
	State                         string
	CreatedAt, ExpiresAt          time.Time
	DecidedAt                     *time.Time
}

// ArgumentsHash is the binding of an approval to a call's arguments, with their canonical JSON (encoding/json sorts
// object keys, so equal arguments give equal bytes).
func ArgumentsHash(args map[string]any) (hash string, canonical []byte, err error) {
	if args == nil {
		args = map[string]any{}
	}
	canonical, err = json.Marshal(args)
	if err != nil {
		return "", nil, fmt.Errorf("encode the tool arguments: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), canonical, nil
}

// GateStatus is what a risky call may do now.
type GateStatus int

const (
	// GateApproved: an approval of exactly this call existed and is now used up; run it.
	GateApproved GateStatus = iota
	// GatePending: the person has not decided; the call is refused with the approval's link.
	GatePending
	// GateDenied: the person denied this exact call and the denial has not expired; the call is refused.
	GateDenied
)

// Gate decides one risky call of the authorization g with the given arguments.
func (a *Authorizer) Gate(ctx context.Context, g Grant, tool string, args map[string]any) (GateStatus, string, error) {
	hash, canonical, err := ArgumentsHash(args)
	if err != nil {
		return 0, "", err
	}
	if len(canonical) > maxApprovalArguments {
		return 0, "", errors.New("the arguments are too large for the person to review; send fewer")
	}
	if a.ApprovalTTL <= 0 || a.MaxPendingApprovals <= 0 {
		return 0, "", errors.New("MCP approvals are not configured")
	}
	var status GateStatus
	var id string
	err = a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		now := a.now()
		if err := a.expireStale(ctx, tx, g.User.ID, now); err != nil {
			return err
		}
		// Single use: the row is claimed by the UPDATE; a concurrent identical call skips a row another one holds.
		err := tx.QueryRow(ctx, `UPDATE paperboat.mcp_approvals SET state='used', used_at=$5 WHERE id=(
 SELECT id FROM paperboat.mcp_approvals WHERE consent_id=$1 AND tool=$2 AND arguments_hash=$3 AND state='approved' AND expires_at > $4
 ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id`, g.ConsentID, tool, hash, now, now).Scan(&id)
		if err == nil {
			status = GateApproved
			return a.approvalEvent(ctx, tx, g.User.ID, "mcp.approval.used", id, tool, g.ConsentID, audit.ActorUser)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("claim the MCP approval: %w", err)
		}
		var state string
		err = tx.QueryRow(ctx, `SELECT id, state FROM paperboat.mcp_approvals WHERE consent_id=$1 AND tool=$2 AND arguments_hash=$3 AND state IN ('pending','denied') AND expires_at > $4
 ORDER BY created_at DESC LIMIT 1`, g.ConsentID, tool, hash, now).Scan(&id, &state)
		if err == nil {
			status = GatePending
			if state == "denied" {
				status = GateDenied
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the MCP approval: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.mcp_approvals WHERE user_id=$1 AND created_at < $2`, g.User.ID, now.Add(-approvalRetention)); err != nil {
			return fmt.Errorf("delete old MCP approvals: %w", err)
		}
		var pending int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM paperboat.mcp_approvals WHERE user_id=$1 AND state='pending'`, g.User.ID).Scan(&pending); err != nil {
			return fmt.Errorf("count the MCP approvals: %w", err)
		}
		if pending >= a.MaxPendingApprovals {
			return ErrTooManyApprovals
		}
		id = "mcpappr_" + uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO paperboat.mcp_approvals (id, consent_id, user_id, tool, arguments, arguments_hash, created_at, expires_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, id, g.ConsentID, g.User.ID, tool, canonical, hash, now, now.Add(a.ApprovalTTL)); err != nil {
			return fmt.Errorf("create the MCP approval: %w", err)
		}
		status = GatePending
		return a.approvalEvent(ctx, tx, g.User.ID, "mcp.approval.requested", id, tool, g.ConsentID, audit.ActorUser)
	})
	return status, id, err
}

// expireStale ends the account's pending and approved approvals past their time, auditing each once.
func (a *Authorizer) expireStale(ctx context.Context, tx *db.Tx, userID string, now time.Time) error {
	rows, err := tx.Query(ctx, `UPDATE paperboat.mcp_approvals SET state='expired' WHERE user_id=$1 AND state IN ('pending','approved') AND expires_at <= $2
 RETURNING id, tool, consent_id`, userID, now)
	if err != nil {
		return fmt.Errorf("expire MCP approvals: %w", err)
	}
	type expired struct{ id, tool, consent string }
	var all []expired
	for rows.Next() {
		var e expired
		if err := rows.Scan(&e.id, &e.tool, &e.consent); err != nil {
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
		if err := a.approvalEvent(ctx, tx, userID, "mcp.approval.expired", e.id, e.tool, e.consent, audit.ActorSystem); err != nil {
			return err
		}
	}
	return nil
}

func (a *Authorizer) approvalEvent(ctx context.Context, tx *db.Tx, userID, eventType, id, tool, consentID string, actor audit.ActorType) error {
	return a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: actor, EventType: eventType, ResourceType: "user", ResourceID: userID,
		IdempotencyKey: eventType + ":" + id, Metadata: map[string]any{"approval_id": id, "tool": tool, "authorization_id": consentID}})
}

const approvalColumns = `a.id, a.consent_id, c.client_id, a.tool, a.arguments, a.state, a.created_at, a.expires_at, a.decided_at`

func scanApproval(row pgx.Row) (Approval, error) {
	var ap Approval
	err := row.Scan(&ap.ID, &ap.ConsentID, &ap.ClientID, &ap.Tool, &ap.Arguments, &ap.State, &ap.CreatedAt, &ap.ExpiresAt, &ap.DecidedAt)
	return ap, err
}

// Approval returns the account's approval id; a stale one is ended first, so the state is current.
func (a *Authorizer) Approval(ctx context.Context, userID, id string) (Approval, error) {
	var out Approval
	err := a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		out, err = a.approvalTx(ctx, tx, userID, id)
		return err
	})
	return out, err
}

// approvalTx reads and locks the account's approval after ending stale ones.
func (a *Authorizer) approvalTx(ctx context.Context, tx *db.Tx, userID, id string) (Approval, error) {
	if err := a.expireStale(ctx, tx, userID, a.now()); err != nil {
		return Approval{}, err
	}
	ap, err := scanApproval(tx.QueryRow(ctx, `SELECT `+approvalColumns+` FROM paperboat.mcp_approvals a JOIN paperboat.mcp_authorizations c USING (consent_id)
 WHERE a.id=$1 AND a.user_id=$2 FOR UPDATE OF a`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, ErrNotFound
	}
	return ap, err
}

// Decide approves or denies the account's pending approval id. The caller has checked that the request came from the
// person's own browser session.
func (a *Authorizer) Decide(ctx context.Context, userID, id string, approve bool) (Approval, error) {
	var out Approval
	err := a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		ap, err := a.approvalTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		out = ap
		var live bool
		if err := tx.QueryRow(ctx, `SELECT revoked_at IS NULL AND created_at > $2 FROM paperboat.mcp_authorizations WHERE consent_id=$1`, ap.ConsentID, a.now().Add(-a.MaxAge)).Scan(&live); err != nil {
			return fmt.Errorf("read the MCP authorization of the approval: %w", err)
		}
		if ap.State != "pending" || !live {
			return ErrApprovalState
		}
		state, eventType := "denied", "mcp.approval.denied"
		if approve {
			state, eventType = "approved", "mcp.approval.approved"
		}
		now := a.now()
		if _, err := tx.Exec(ctx, `UPDATE paperboat.mcp_approvals SET state=$2, decided_at=$3 WHERE id=$1`, id, state, now); err != nil {
			return fmt.Errorf("store the MCP approval decision: %w", err)
		}
		out.State, out.DecidedAt = state, &now
		return a.approvalEvent(ctx, tx, userID, eventType, id, ap.Tool, ap.ConsentID, audit.ActorUser)
	})
	return out, err
}
