package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// ErrNoAccount means the WorkOS user has no active Paperboat account: never signed up, suspended or deleted.
var ErrNoAccount = errors.New("this sign-in has no active Paperboat account")

// ErrAuthorizationEnded means the client's authorization expired or was revoked; the client must sign in again.
var ErrAuthorizationEnded = errors.New("this MCP client's authorization has ended")

// ErrApprovalWaits means the person has to approve the agent in the console first (waitsSQL).
var ErrApprovalWaits = errors.New("this AI agent waits for its person's approval")

// waitsSQL: the authorization a has to be approved in the console first. The hosted sign-in connects an agent, and a company
// with SAML signs in there as anybody with an address in its domains, without this server hearing of it. Only the person can
// approve: no company opens their own account here (package auth, company_account.go).
const waitsSQL = `(a.approved_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.users u WHERE u.id=a.user_id
 AND (u.saml_reaches OR EXISTS(SELECT 1 FROM paperboat.saml_domains d WHERE d.domain=split_part(lower(u.primary_email),'@',2)))))`

// approveForTeamsSQL: an agent connected right after the company sign-in of a team that requires one is approved there.
const approveForTeamsSQL = `INSERT INTO paperboat.team_agents(team_id, consent_id, account_id, approved_at)
 SELECT team_id, $1, account_id, now() FROM paperboat.team_members WHERE account_id=$2 AND active AND team_signed_in(team_id, account_id) ON CONFLICT DO NOTHING`

// touchInterval bounds how often a busy authorization's last_used_at is written.
const touchInterval = time.Minute

// Revoker ends a user's connected-application authorizations of a client (the sign-in provider).
type Revoker interface {
	RevokeAuthorizedApplication(ctx context.Context, subject, clientID string) error
}

// Authorizer turns checked token claims into the Paperboat account they act for, on every request: the account must
// be active now, and the authorization (the token's consent) must be neither revoked nor older than MaxAge.
type Authorizer struct {
	DB      *db.DB
	Audit   *audit.Writer
	Revoker Revoker
	MaxAge  time.Duration
	Now     func() time.Time

	revokeFailing atomic.Bool
}

type authorizationRow struct {
	userID, clientID      string
	clientName            *string
	writeToolsets         []string
	createdAt, lastUsedAt time.Time
	revoked, providerDone bool
	waits                 bool
}

// Grant is what one hosted MCP request may do: the account, the authorization (consent) it uses, and the toolsets
// whose write tools the person allowed for it. It is read from the database on every request, so a change in the
// console applies to the agent's next call.
type Grant struct {
	User          auth.User
	ConsentID     string
	ClientID      string
	ClientName    string
	WriteToolsets []string
}

// Authorize returns the account c acts for, ErrNoAccount, ErrAuthorizationEnded, ErrApprovalWaits, ErrInvalidToken (a consent that
// belongs to another account or client), or a database error.
func (a *Authorizer) Authorize(ctx context.Context, c Claims) (auth.User, error) {
	g, err := a.Grant(ctx, c, "")
	return g.User, err
}

func (a *Authorizer) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// HostedToolsets are the toolsets a person can allow: those with a hosted tool that needs a scope of its own.
func HostedToolsets() []string {
	var out []string
	for _, tool := range mcpcatalog.Shared() {
		if tool.Scope != "" && !slices.Contains(out, tool.Toolset) {
			out = append(out, tool.Toolset)
		}
	}
	slices.Sort(out)
	return out
}

// Grant is Authorize returning the whole grant. clientName is what the client calls itself in this request. The first name
// stays for the whole authorization: a client cannot take another agent's name after the person allowed it something. Where
// the person signed the agent in on this server (agenttokens), that is the name they saw, and what they ticked there is
// what the agent starts with; elsewhere it starts with everything allowed, which the person unticks in Settings.
func (a *Authorizer) Grant(ctx context.Context, c Claims, clientName string) (Grant, error) {
	clientName = CleanClientName(clientName)
	now := a.now()
	var user auth.User
	var row authorizationRow
	var ended bool
	err := a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		ended = false
		// The same identity lookup as sign-in (auth.resolveProviderIdentity), limited to active accounts.
		err := tx.QueryRow(ctx, `SELECT u.id, u.workos_subject, u.primary_email, u.display_name, u.status, u.role, u.created_at
 FROM paperboat.users u WHERE u.status='active' AND (u.workos_subject=$1 OR EXISTS(
 SELECT 1 FROM paperboat.user_identities i WHERE i.user_id=u.id AND i.provider='workos' AND i.provider_subject=$1))
 ORDER BY u.id LIMIT 1`, c.Subject).Scan(&user.ID, &user.ProviderSubject, &user.PrimaryEmail, &user.DisplayName, &user.Status, &user.Role, &user.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAccount
		}
		if err != nil {
			return fmt.Errorf("read the MCP caller's account: %w", err)
		}
		inserted, err := tx.Exec(ctx, `INSERT INTO paperboat.mcp_authorizations (consent_id, user_id, subject, client_id, client_name, write_toolsets, created_at, last_used_at)
 SELECT $1::text, $2::text, $3::text, $4::text, coalesce(signed_in.name, nullif($5::text, '')), coalesce(signed_in.write_toolsets, $7::text[]), $6::timestamptz, $6::timestamptz
 FROM (SELECT 1) AS always LEFT JOIN (SELECT c.name, r.write_toolsets FROM paperboat.agent_consents r JOIN paperboat.agent_clients c USING (client_id) WHERE r.id=$1::text) AS signed_in ON true
 ON CONFLICT (consent_id) DO NOTHING`, c.ConsentID, user.ID, c.Subject, c.ClientID, clientName, now, HostedToolsets())
		if err != nil {
			return fmt.Errorf("record the MCP authorization: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT user_id, client_id, client_name, write_toolsets, created_at, last_used_at, revoked_at IS NOT NULL, workos_revoked_at IS NOT NULL, `+waitsSQL+`
 FROM paperboat.mcp_authorizations a WHERE consent_id=$1 FOR UPDATE`, c.ConsentID).Scan(&row.userID, &row.clientID, &row.clientName, &row.writeToolsets, &row.createdAt, &row.lastUsedAt, &row.revoked, &row.providerDone, &row.waits); err != nil {
			return fmt.Errorf("read the MCP authorization: %w", err)
		}
		if row.userID != user.ID || row.clientID != c.ClientID {
			return ErrInvalidToken
		}
		client := Client{ID: c.ConsentID, ClientID: c.ClientID, ClientName: row.clientName}
		if inserted.RowsAffected() == 1 {
			// Old rows of this account go now, so the table stays bounded without a sweeper. Only rows WorkOS confirmed
			// revoked: a deleted row whose refresh token still worked would come back as a new authorization.
			if _, err := tx.Exec(ctx, `DELETE FROM paperboat.mcp_authorizations WHERE user_id=$1 AND created_at < $2 AND workos_revoked_at IS NOT NULL`, user.ID, now.Add(-2*a.MaxAge)); err != nil {
				return fmt.Errorf("delete old MCP authorizations: %w", err)
			}
			if !row.waits {
				if _, err := tx.Exec(ctx, approveForTeamsSQL, c.ConsentID, user.ID); err != nil {
					return fmt.Errorf("approve the new agent for its person's teams: %w", err)
				}
			}
			return a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: user.ID, ActorType: audit.ActorUser, EventType: "agent.connected",
				ResourceType: "user", ResourceID: user.ID, IdempotencyKey: "agent.connected:" + c.ConsentID,
				Metadata: clientDetails(client, map[string]any{"toolsets": row.writeToolsets})})
		}
		if !row.revoked && now.Sub(row.createdAt) > a.MaxAge {
			if _, err := tx.Exec(ctx, `UPDATE paperboat.mcp_authorizations SET revoked_at=$2 WHERE consent_id=$1`, c.ConsentID, now); err != nil {
				return fmt.Errorf("end the expired MCP authorization: %w", err)
			}
			row.revoked = true
			if err := a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: user.ID, ActorType: audit.ActorSystem, EventType: "agent.sign_in_expired",
				ResourceType: "user", ResourceID: user.ID, IdempotencyKey: "agent.sign_in_expired:" + c.ConsentID,
				Metadata: clientDetails(client, nil)}); err != nil {
				return err
			}
		}
		if row.revoked {
			ended = true
			return nil
		}
		named := row.clientName == nil && clientName != ""
		if named {
			row.clientName = &clientName
		}
		if named || now.Sub(row.lastUsedAt) >= touchInterval {
			if _, err := tx.Exec(ctx, `UPDATE paperboat.mcp_authorizations SET last_used_at=$2, client_name=$3 WHERE consent_id=$1`, c.ConsentID, now, row.clientName); err != nil {
				return fmt.Errorf("touch the MCP authorization: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Grant{}, err
	}
	if ended {
		if !row.providerDone {
			a.revokeAtProvider(ctx, c.Subject, c.ClientID)
		}
		return Grant{}, ErrAuthorizationEnded
	}
	if row.waits {
		return Grant{}, ErrApprovalWaits
	}
	g := Grant{User: user, ConsentID: c.ConsentID, ClientID: c.ClientID, WriteToolsets: row.writeToolsets}
	if row.clientName != nil {
		g.ClientName = *row.clientName
	}
	return g, nil
}

// revokeAtProvider ends the refresh tokens of subject's authorizations of clientID, so the client stops refreshing into
// refusals and signs in again. WorkOS revokes per user and client, never one consent, so every ended row of that
// pair is marked done. A failure is reported and asked again on the client's next call.
func (a *Authorizer) revokeAtProvider(ctx context.Context, subject, clientID string) {
	if err := a.Revoker.RevokeAuthorizedApplication(ctx, subject, clientID); err != nil {
		if ctx.Err() == nil && !a.revokeFailing.Swap(true) { // one report per run of failures
			supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp_auth", "workos_revoke", "mcp_workos_revoke_failed", err)
		}
		return
	}
	a.revokeFailing.Store(false)
	if _, err := a.DB.SQL().ExecContext(ctx, `UPDATE paperboat.mcp_authorizations SET workos_revoked_at=$3
 WHERE subject=$1 AND client_id=$2 AND revoked_at IS NOT NULL AND workos_revoked_at IS NULL`, subject, clientID, time.Now()); err != nil {
		supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp_auth", "workos_revoke", "mcp_workos_revoke_record_failed", err)
	}
}
