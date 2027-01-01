package auth

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var (
	// ErrAPITokenUnusable: the API token is revoked, expired or not its creator's.
	ErrAPITokenUnusable = errors.New("api token is revoked or expired")
	// ErrOutsideTokenScope: the request's API token scope does not cover the machine action.
	ErrOutsideTokenScope = errors.New("this API token's scope does not cover this machine action")
)

// APITokenSessionRequest describes the computer that signs in with an API token.
type APITokenSessionRequest struct {
	TokenID, Account, Label, DeviceType, OS string
	// EnrolledMachineID names the paired machine the CLI runs on; the session becomes that machine's login
	// (as a browser login there), so it may name the machine as the source of an exec. Empty for an SDK.
	EnrolledMachineID string
}

// StartAPITokenSession turns a live API token into an ordinary CLI session of its creator that
// carries the token (PLAN F18-06): pb works as after a browser login, the session ends with the
// token, and every machine authorization of it also checks the token's scope.
func (s *DeviceService) StartAPITokenSession(ctx context.Context, in APITokenSessionRequest) (TokenSet, error) {
	if in.Label == "" || len(in.Label) > s.cfg.MaxClientLabelLength || strings.TrimSpace(in.OS) == "" || !slices.Contains([]string{"desktop", "server", "container"}, in.DeviceType) {
		return TokenSet{}, &DeviceError{Code: "validation_failed"}
	}
	if err := planlimits.AllowSDKRequest(in.Account, in.TokenID, "sessions"); err != nil {
		return TokenSet{}, err
	}
	access, refresh := randomToken(32), randomToken(32)
	sessionID := newID("session")
	scopes := normalizedScopes(s.cfg.AllowedScopes)
	if err := s.checkNetwork(ctx, audit.ClientFrom(ctx).IP); err != nil {
		return TokenSet{}, err
	}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var expires time.Time
		err := tx.QueryRow(ctx, `SELECT expires_at FROM api_tokens WHERE id=$1 AND account_id=$2 AND revoked_at IS NULL AND expires_at>now() FOR UPDATE`, in.TokenID, in.Account).Scan(&expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAPITokenUnusable
		}
		if err != nil {
			return err
		}
		now := s.now()
		session := dbsqlc.CreateClientSessionParams{ID: sessionID, UserID: in.Account, ClientID: s.cfg.ClientID, ClientLabel: in.Label, DeviceType: in.DeviceType, Os: strings.TrimSpace(in.OS), Scopes: scopes, CreatedAt: now, ApprovedAt: now}
		if err := CreateClientSessionTx(ctx, tx, ByAPIToken(in.TokenID), session, access, refresh, s.tokenPolicy()); err != nil {
			return err
		}
		// Same rule as a browser login on a paired machine: a stale or foreign machine id leaves an account login.
		// So does, for a team's token, a machine that is not the team's own.
		if in.EnrolledMachineID != "" {
			var here bool
			if err := tx.QueryRow(ctx, `SELECT team_id IS NULL OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.owner_team_id=api_tokens.team_id) FROM api_tokens WHERE id=$1`, in.TokenID, in.EnrolledMachineID).Scan(&here); err != nil {
				return err
			}
			if !here {
				in.EnrolledMachineID = ""
			}
		}
		if in.EnrolledMachineID != "" {
			if _, err := tx.Queries().BindCLIClientSessionToUserMachine(ctx, dbsqlc.BindCLIClientSessionToUserMachineParams{TargetMachineID: sql.NullString{String: in.EnrolledMachineID, Valid: true}, TargetCLISessionID: sessionID, TargetUserID: in.Account}); err != nil {
				return err
			}
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: in.Account, ActorType: audit.ActorUser, EventType: "api_token.signed_in", ResourceType: "client_session", ResourceID: sessionID,
			IdempotencyKey: "api_token.signed_in:" + sessionID, Metadata: map[string]any{"api_token_id": in.TokenID, "token_expires_at": expires}})
	})
	if err != nil {
		return TokenSet{}, err
	}
	return TokenSet{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: int(s.cfg.AccessTokenLifetime / time.Second), Scope: scopes, CLIClientSessionID: sessionID}, nil
}

type apiTokenKey struct{}

// WithAPIToken marks ctx as a request made with an API token (directly or through a token-backed
// session); machine authorizations then also check the token's scope.
func WithAPIToken(ctx context.Context, tokenID string) context.Context {
	return context.WithValue(ctx, apiTokenKey{}, tokenID)
}

type scopedTokenKey struct{}

// WithScopedToken marks ctx as a request of an API token that has a scope: lists and reads then leave out what the scope
// does not cover (ScopedToken).
func WithScopedToken(ctx context.Context, tokenID string) context.Context {
	return context.WithValue(ctx, scopedTokenKey{}, tokenID)
}

// ScopedToken is the request's API token when it has a scope, else NULL: the argument of paperboat.api_token_scope_sees
// and api_token_scope_sees_item in every list query.
func ScopedToken(ctx context.Context) sql.NullString {
	id, _ := ctx.Value(scopedTokenKey{}).(string)
	return sql.NullString{String: id, Valid: id != ""}
}

// CredentialSees reports whether the request's own credential covers one thing of account: it belongs to the workspace
// the request is pinned to, and to the API token's scope when it has one (kinds: workspace_sees_item,
// api_token_scope_sees_item).
func (s *DeviceService) CredentialSees(ctx context.Context, account, kind, id string) (bool, error) {
	return credentialSees(ctx, s.db, account, kind, id)
}

// CredentialSees is DeviceService.CredentialSees for the console's routes, which an API token may also call.
func (s *Service) CredentialSees(ctx context.Context, account, kind, id string) (bool, error) {
	return credentialSees(ctx, s.db, account, kind, id)
}

func credentialSees(ctx context.Context, store *db.DB, account, kind, id string) (sees bool, err error) {
	if kind == "access_key" { // seen with the tunnel it opens
		err = store.SQL().QueryRowContext(ctx, `SELECT resource_kind,resource_id FROM paperboat.access_keys WHERE id=$1`, id).Scan(&kind, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	pin, _ := workspace.Pinned(ctx)
	if kind == "team_machine" { // the pinned team's own, not one that is only shared with it
		err = store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.user_machines WHERE id=$1 AND owner_team_id=$2)`, id, pin.TeamID).Scan(&sees)
		return sees, err
	}
	if kind == "enrollment" { // a personal token has those of every workspace
		err = store.SQL().QueryRowContext(ctx, `SELECT $2='' OR EXISTS(SELECT 1 FROM paperboat.user_machine_pairings WHERE id=$1 AND workspace_team_id=$2)`, id, pin.TeamID).Scan(&sees)
		return sees, err
	}
	err = store.SQL().QueryRowContext(ctx, `SELECT paperboat.workspace_sees_item($1,nullif($2,''),$3,$4) AND ($5::text IS NULL OR paperboat.api_token_scope_sees_item($5,$3,$4))`,
		account, pin.TeamID, kind, id, ScopedToken(ctx)).Scan(&sees)
	return sees, err
}

// APITokenFromContext returns the API token the request was made with, if any.
func APITokenFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(apiTokenKey{}).(string)
	return id, ok && id != ""
}
