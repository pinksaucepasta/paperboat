package apitokens

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

const tokenColumns = `t.id, t.account_id, coalesce(t.team_id,''), t.name, 'user:'||u.primary_email, u.display_name,
 t.created_at, t.expires_at, t.last_used_at, t.revoked_at, t.scope, t.permissions,
 t.sso_approved_at IS NULL AND EXISTS(SELECT 1 FROM teams w JOIN team_members m USING(team_id) WHERE w.team_id=t.team_id AND w.sso_required
  AND m.account_id=t.account_id AND NOT m.sso_exempt AND w.owner_account<>m.account_id)`

// Create issues a token for actor in ws and returns it with its secret, which is only stored as
// a hash. With an idempotency key, a repeated create (same key, same request) within
// api_tokens.retry_seconds returns the same token and secret instead of a new token: the secret is
// held encrypted for that window only, so a response lost on the way back is not a lost secret.
func (s *Service) Create(ctx context.Context, actor string, ws workspace.Scope, in CreateInput, idempotencyKey string) (Token, string, error) {
	if !policy.ValidName(in.Name) {
		return Token{}, "", ErrInvalidName
	}
	if idempotencyKey != "" && !idempotencyKeyPattern.MatchString(idempotencyKey) {
		return Token{}, "", ErrInvalidIdempotencyKey
	}
	requestHash := createRequestHash(ws, in)
	lifetime, err := s.lifetime(in.ExpiresInDays)
	if err != nil {
		return Token{}, "", err
	}
	scope, errs := ParseScope(in.Scope)
	if len(errs) > 0 {
		return Token{}, "", &ScopeError{Errors: errs}
	}
	permissions, err := auth.ParseTokenPermissions(in.Permissions)
	if err != nil {
		return Token{}, "", &PermissionError{Reason: err.Error()}
	}
	if permissions != nil && len(permissions) == 0 && scope == nil {
		return Token{}, "", &PermissionError{Reason: "choose at least one permission or machine action, or leave both out for full access"}
	}
	permissionsJSON, err := json.Marshal(permissions)
	if err != nil {
		return Token{}, "", fmt.Errorf("encode api token permissions: %w", err)
	}
	if permissions == nil {
		permissionsJSON = []byte("{}")
	} else if scope == nil {
		scope = []policy.ScopeEntry{} // limited, with no machine actions
	}
	var scopeJSON []byte
	if scope != nil {
		if scopeJSON, err = json.Marshal(scope); err != nil {
			return Token{}, "", fmt.Errorf("encode api token scope: %w", err)
		}
	}
	id, err := newID()
	if err != nil {
		return Token{}, "", fmt.Errorf("create api token id: %w", err)
	}
	secret, hash, err := newSecret()
	if err != nil {
		return Token{}, "", fmt.Errorf("create api token secret: %w", err)
	}
	var token Token
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := workspace.ValidateTx(ctx, tx, actor, ws); err != nil {
			return err
		}
		if s.ownAccounts {
			if err := signinrules.CheckAddress(ctx, tx); err != nil {
				return err
			}
		}
		var scopeRows []policy.Row
		if len(scope) > 0 {
			w := teams.Workspace{TeamID: ws.TeamID}
			if ws.TeamID == "" {
				w.Owner = actor
			}
			rows, errs, err := teams.TokenScopeRowsTx(ctx, tx, w, actor, scope)
			if err != nil {
				return err
			}
			if len(errs) > 0 {
				return &ScopeError{Errors: errs}
			}
			scopeRows = rows
		}
		// The user row lock serializes the per-member count with concurrent creates.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id=$1 FOR UPDATE`, actor); err != nil {
			return err
		}
		if idempotencyKey != "" {
			replayed, replaySecret, err := s.replayCreateTx(ctx, tx, actor, idempotencyKey, requestHash)
			if err != nil || replaySecret != "" {
				token, secret = replayed, replaySecret
				return err
			}
		}
		var live int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM api_tokens WHERE account_id=$1 AND coalesce(team_id,'')=$2
		 AND revoked_at IS NULL AND expires_at>now()`, actor, ws.TeamID).Scan(&live); err != nil {
			return err
		}
		if live >= s.limits.MaxPerMember {
			return ErrLimit
		}
		// An expired token of this name gives it up.
		var expired string
		err := tx.QueryRow(ctx, `SELECT id FROM api_tokens WHERE account_id=$1 AND coalesce(team_id,'')=$2 AND name=$3
		 AND revoked_at IS NULL AND expires_at<=now() FOR UPDATE`, actor, ws.TeamID, in.Name).Scan(&expired)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			if _, err := s.revokeTx(ctx, tx, actor, ws, expired); err != nil {
				return err
			}
		}
		now := s.now().UTC()
		if _, err := tx.Exec(ctx, `INSERT INTO api_tokens(id, account_id, team_id, name, secret_hash, scope, permissions, created_at, expires_at, sso_approved_at)
		 VALUES($1,$2,nullif($3,''),$4,$5,$6,$7,$8,$9,CASE WHEN team_signed_in($3,$2) THEN now() END)`, id, actor, ws.TeamID, in.Name, hash, scopeJSON, permissionsJSON, now, now.Add(lifetime)); err != nil {
			return mapInsertError(err)
		}
		for _, r := range scopeRows {
			for _, p := range r.Ports {
				if _, err := tx.Exec(ctx, `INSERT INTO api_token_scope_rules(token_id,entry,target_kind,target_id,action,ports,service_range) VALUES($1,$2,$3,$4,$5,int4range($6,$7,'[]'),nullif($8,''))`,
					id, r.Rule, r.TargetKind, r.TargetID, r.Action, p.From, p.To, r.TargetRange); err != nil {
					return err
				}
			}
		}
		if token, err = getTx(ctx, tx, id, false); err != nil {
			return err
		}
		if idempotencyKey != "" {
			if err := s.rememberCreateTx(ctx, tx, actor, idempotencyKey, requestHash, id, secret); err != nil {
				return err
			}
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "api_token.created",
			ResourceType: "api_token", ResourceID: id, Metadata: map[string]any{"workspace": ws.ID, "name": in.Name,
				"expires_at": token.ExpiresAt, "scoped": scope != nil, "permissions": permissions}})
	})
	if err != nil {
		return Token{}, "", fmt.Errorf("create api token: %w", err)
	}
	return token, secret, nil
}

func mapInsertError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "api_tokens_live_name" {
		return ErrNameTaken
	}
	return err
}

// Page is one keyset page of a workspace's tokens, newest first. Total counts every token the cursor pages
// through (those matching the state filter); Active and Ended count all the actor can see, whatever the filter.
type Page struct {
	Items         []Token
	NextCursor    string
	Total         int
	Active, Ended int
}

// ListState filters List: "" is every token, StateActive the live ones, StateEnded the revoked and expired.
const (
	StateActive = "active"
	StateEnded  = "ended"
)

// List pages actor's own tokens in ws, or every member's when actor owns or administers ws, newest first
// (limit 0 is 50, at most 200), optionally only the active or only the ended ones. The cursor names the last
// token sent and is bound to the workspace and the state.
func (s *Service) List(ctx context.Context, actor string, ws workspace.Scope, state string, limit int, cursor string) (Page, error) {
	if limit == 0 {
		limit = paging.DefaultLimit
	}
	// The cursor is a position in this actor's view of the workspace's tokens of one state.
	list := paging.List{Name: "api-tokens-" + state, Owner: actor + "/" + ws.ID}
	after, err := decodeListCursor(list, cursor)
	if limit < 1 || limit > paging.MaximumLimit || err != nil || (state != "" && state != StateActive && state != StateEnded) {
		return Page{}, ErrInvalidPage
	}
	var page Page
	q := workspace.InventoryFiltersFromContext(ctx).Q
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := workspace.ValidateTx(ctx, tx, actor, ws); err != nil {
			return err
		}
		admin, err := manages(ctx, tx, actor, ws)
		if err != nil {
			return err
		}
		self := auth.ScopedToken(ctx) // a scoped token sees only itself: another's scope names machines
		const visible = ` FROM api_tokens t JOIN users u ON u.id=t.account_id WHERE coalesce(t.team_id,'')=$1 AND ($2 OR t.account_id=$3) AND ($4='' OR position(lower($4) in lower(t.name))>0) AND ($5::text IS NULL OR t.id=$5)`
		now := s.now().UTC()
		const live = `(t.revoked_at IS NULL AND t.expires_at>$6)`
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE `+live+`), count(*) FILTER (WHERE NOT `+live+`)`+visible,
			ws.TeamID, admin, actor, q, self, now).Scan(&page.Active, &page.Ended); err != nil {
			return err
		}
		page.Total = page.Active + page.Ended
		if state == StateActive {
			page.Total = page.Active
		} else if state == StateEnded {
			page.Total = page.Ended
		}
		rows, err := tx.Query(ctx, `SELECT `+tokenColumns+visible+`
		 AND ($7='' OR ($7='active')=`+live+`)
		 AND ($8::timestamptz IS NULL OR (t.created_at, t.id) < ($8, $9)) ORDER BY t.created_at DESC, t.id DESC LIMIT $10`,
			ws.TeamID, admin, actor, q, self, now, state, after.at, after.id, limit+1)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Token, error) { return scanToken(row) })
		return err
	})
	if err != nil {
		return Page{}, fmt.Errorf("list api tokens: %w", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = list.Cursor(last.CreatedAt.UTC().Format(time.RFC3339Nano), last.ID)
	}
	return page, nil
}

type listPosition struct {
	at *time.Time
	id string
}

func decodeListCursor(list paging.List, cursor string) (listPosition, error) {
	position, err := list.Position(cursor, 2)
	if err != nil {
		return listPosition{}, ErrInvalidPage
	}
	if position == nil {
		return listPosition{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, position[0])
	if err != nil || position[1] == "" {
		return listPosition{}, ErrInvalidPage
	}
	return listPosition{at: &at, id: position[1]}, nil
}

// revokeTx revokes token id, which the caller locked and checked that actor may revoke.
func (s *Service) revokeTx(ctx context.Context, tx *db.Tx, actor string, ws workspace.Scope, id string) (Token, error) {
	now := s.now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at=$2, revoked_by=$3 WHERE id=$1`, id, now, actor); err != nil {
		return Token{}, err
	}
	// Its pb sessions end with it.
	if _, err := tx.Exec(ctx, `UPDATE cli_client_sessions SET state='revoked',revoked_at=$2,revocation_reason='api_token_revoked',version=version+1 WHERE api_token_id=$1 AND state='active'`, id, now); err != nil {
		return Token{}, err
	}
	token, err := getTx(ctx, tx, id, false)
	if err != nil {
		return Token{}, err
	}
	return token, s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "api_token.revoked",
		ResourceType: "api_token", ResourceID: id, Metadata: map[string]any{"workspace": ws.ID, "name": token.Name, "created_by": token.AccountID}})
}

// Revoke revokes token id in ws when actor created it or owns or administers ws. Revoking a
// revoked token returns it unchanged. A token actor may not see is ErrNotFound.
func (s *Service) Revoke(ctx context.Context, actor string, ws workspace.Scope, id string) (Token, error) {
	var token Token
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := workspace.ValidateTx(ctx, tx, actor, ws); err != nil {
			return err
		}
		var err error
		if token, err = getTx(ctx, tx, id, true); err != nil {
			return err
		}
		if token.Workspace != ws {
			return ErrNotFound
		}
		if token.AccountID != actor {
			admin, err := manages(ctx, tx, actor, ws)
			if err != nil {
				return err
			}
			if !admin {
				return ErrNotFound
			}
		}
		if token.RevokedAt != nil {
			return nil
		}
		token, err = s.revokeTx(ctx, tx, actor, ws, id)
		return err
	})
	if err != nil {
		return Token{}, fmt.Errorf("revoke api token: %w", err)
	}
	return token, nil
}

// Approve lets actor's own token id into its team that requires the company sign-in, for as long as the token lives. It needs
// such a sign-in now; ValidateTx asks for it.
func (s *Service) Approve(ctx context.Context, actor string, ws workspace.Scope, id string) (Token, error) {
	var token Token
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := workspace.ValidateTx(ctx, tx, actor, ws); err != nil {
			return err
		}
		var err error
		if token, err = getTx(ctx, tx, id, true); err != nil {
			return err
		}
		if token.Workspace != ws || token.AccountID != actor || token.RevokedAt != nil {
			return ErrNotFound
		}
		if !token.NeedsApproval {
			return nil
		}
		// An exempt member whose exemption was just taken signs in first, like everybody.
		tag, err := tx.Exec(ctx, `UPDATE api_tokens SET sso_approved_at=now() WHERE id=$1 AND team_signed_in(team_id,account_id)`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return workspace.ErrSSORequired
		}
		token.NeedsApproval = false
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "api_token.approved",
			ResourceType: "api_token", ResourceID: id, Metadata: map[string]any{"workspace": ws.ID, "name": token.Name}})
	})
	if err != nil {
		return Token{}, fmt.Errorf("approve api token: %w", err)
	}
	return token, nil
}

// Authenticate maps a secret to its live token. Any secret that is not a live token of an
// active account is ErrInvalid. The secret is matched by its sha256 in the unique index, so
// no secret bytes are compared in Go. Workspace membership is checked per request by the
// workspace selection, which the caller pins to Principal.Workspace.
func (s *Service) Authenticate(ctx context.Context, secret string) (Principal, error) {
	if !wellFormed(secret) {
		return Principal{}, ErrInvalid
	}
	var p Principal
	var scopeJSON, permissionsJSON []byte
	var lastUsed sql.NullTime
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT t.id, t.name, coalesce(t.team_id,''), t.scope, t.permissions, t.last_used_at,
		 u.id, u.workos_subject, u.primary_email, u.email_verified, u.display_name, u.status, u.role, u.created_at
		 FROM api_tokens t JOIN users u ON u.id=t.account_id
		 WHERE t.secret_hash=$1 AND t.revoked_at IS NULL AND t.expires_at>now() AND u.status='active'`, hashSecret(secret)).Scan(
			&p.TokenID, &p.Name, &p.Workspace.TeamID, &scopeJSON, &permissionsJSON, &lastUsed, &p.User.ID, &p.User.ProviderSubject, &p.User.PrimaryEmail,
			&p.User.EmailVerified, &p.User.DisplayName, &p.User.Status, (*string)(&p.User.Role), &p.User.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalid
		}
		if err != nil {
			return err
		}
		if now := s.now(); !lastUsed.Valid || now.Sub(lastUsed.Time) >= lastUsedInterval {
			_, err = tx.Exec(ctx, `UPDATE api_tokens SET last_used_at=$2 WHERE id=$1 AND (last_used_at IS NULL OR last_used_at<=$3)`,
				p.TokenID, now.UTC(), now.Add(-lastUsedInterval).UTC())
		}
		return err
	})
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return Principal{}, ErrInvalid
		}
		return Principal{}, fmt.Errorf("authenticate api token: %w", err)
	}
	p.Workspace = scopeFor(p.Workspace.TeamID)
	p.Limited = scopeJSON != nil
	if p.Scope, p.Permissions, err = storedLimits(scopeJSON, permissionsJSON); err != nil {
		return Principal{}, err
	}
	return p, nil
}

func getTx(ctx context.Context, tx *db.Tx, id string, lock bool) (Token, error) {
	query := `SELECT ` + tokenColumns + ` FROM api_tokens t JOIN users u ON u.id=t.account_id WHERE t.id=$1`
	if lock {
		query += ` FOR UPDATE OF t`
	}
	rows, err := tx.Query(ctx, query, id)
	if err != nil {
		return Token{}, err
	}
	token, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (Token, error) { return scanToken(row) })
	if errors.Is(err, pgx.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	return token, err
}

func scanToken(row pgx.Row) (Token, error) {
	var t Token
	var teamID string
	var lastUsed, revoked sql.NullTime
	var scopeJSON, permissionsJSON []byte
	if err := row.Scan(&t.ID, &t.AccountID, &teamID, &t.Name, &t.CreatedBy, &t.CreatedByName, &t.CreatedAt, &t.ExpiresAt, &lastUsed, &revoked, &scopeJSON, &permissionsJSON, &t.NeedsApproval); err != nil {
		return Token{}, err
	}
	t.Workspace = scopeFor(teamID)
	if lastUsed.Valid {
		t.LastUsedAt = &lastUsed.Time
	}
	if revoked.Valid {
		t.RevokedAt = &revoked.Time
	}
	var err error
	t.Scope, t.Permissions, err = storedLimits(scopeJSON, permissionsJSON)
	return t, err
}

func storedLimits(scopeJSON, permissionsJSON []byte) ([]policy.ScopeEntry, auth.TokenPermissions, error) {
	permissions, err := auth.ParseTokenPermissions(permissionsJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("stored api token permissions: %w", err)
	}
	if string(scopeJSON) == "[]" { // permissions only
		return nil, permissions, nil
	}
	scope, errs := ParseScope(scopeJSON)
	if len(errs) > 0 {
		return nil, nil, fmt.Errorf("stored api token scope: %w", errs)
	}
	return scope, permissions, nil
}

func scopeFor(teamID string) workspace.Scope {
	if teamID == "" {
		return workspace.Scope{ID: "personal"}
	}
	return workspace.Scope{ID: teamID, TeamID: teamID}
}

// manages reports whether actor owns or administers team ws, and so sees every member's
// tokens. Personal tokens are only ever their creator's.
func manages(ctx context.Context, tx *db.Tx, actor string, ws workspace.Scope) (bool, error) {
	if ws.TeamID == "" {
		return false, nil
	}
	var admin bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM teams t JOIN team_members m USING(team_id)
	 WHERE t.team_id=$1 AND m.account_id=$2 AND m.active AND (m.role='admin' OR t.owner_account=$2))`, ws.TeamID, actor).Scan(&admin)
	return admin, err
}
