// Package signinlinks keeps the one-time links of a server with its own accounts: the first admin, an admin's way back in, a
// new password, an invitation, a confirmed address. The secret stands behind # in the address, so no server log and no
// Referer header carries it; only its hash is stored. Reading what a link is for never uses it up (mail scanners open links);
// TakeTx does.
package signinlinks

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

const (
	FirstAdmin   = "first_admin"
	Admin        = "admin"
	Reset        = "reset"
	Invitation   = "invitation"
	ConfirmEmail = "confirm_email"

	ResetLifetime   = 20 * time.Minute
	AdminLifetime   = time.Hour
	ConfirmLifetime = 24 * time.Hour
	InviteLifetime  = 7 * 24 * time.Hour

	// keepExpired is how long an expired link still says that it expired, and not that it is unknown.
	keepExpired = "7 days"
)

var (
	ErrInvalid = errors.New("the link is not valid, or it was used")
	ErrExpired = errors.New("the link has expired")
)

type Link struct {
	Kind, Email  string
	UserID       string // Reset and Admin: whose
	InvitationID string // Invitation: into a team; empty: to the server only
	Mailed       bool   // it proves the address: it went to Email, or the server's admin made it for Email and hands it over
	CreatedBy    string
	ExpiresAt    time.Time
	// ConfirmEmail: the account that using the link makes, and the hash of the cookie of the browser that asked.
	Name, PasswordHash string
	Browser            []byte
	ResetsFactor       bool // Admin
}

// PublicID names a row of sign_in_links in lists and the audit log: a hash of the hash that is stored, which stays inside.
const PublicID = `'link_'||encode(sha256(token_hash),'hex')`

// OpenInvitations are the invitations by the server's admins that somebody can still accept: to the server only (team_id is
// empty, and nobody was let in with the address yet) or into a team.
const OpenInvitations = `(SELECT ` + PublicID + ` AS id,l.email,'' AS team_id,'' AS team_name,l.created_at AS sent_at,l.expires_at
 FROM sign_in_links l WHERE l.kind='` + Invitation + `' AND l.invitation_id IS NULL AND l.expires_at>now()
 AND NOT EXISTS(SELECT 1 FROM users u WHERE u.canonical_email=paperboat.canonical_email_address(l.email) AND u.status<>'waiting')
 AND NOT EXISTS(SELECT 1 FROM users u WHERE paperboat.canonical_email_address(u.primary_email)=paperboat.canonical_email_address(l.email) AND u.status<>'waiting')
 UNION ALL SELECT i.invitation_id,coalesce(i.recipient_email,u.primary_email,''),t.team_id,coalesce(t.display_name,t.team_id),coalesce(i.mail_requested_at,i.created_at),i.expires_at
 FROM team_invitations i JOIN teams t ON t.team_id=i.team_id AND t.deleted_at IS NULL LEFT JOIN users u ON u.id=i.recipient_account
 WHERE i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now() AND i.directory_user_id IS NULL
 AND i.created_by IN (SELECT user_id FROM operator_accounts WHERE user_id IS NOT NULL))`

// URL is the address of a link on the console or the admin panel.
func URL(origin, token string) string { return strings.TrimRight(origin, "/") + "/link#token=" + token }

// CreateTx stores the link and returns its secret. It replaces an older link for the same thing.
func CreateTx(ctx context.Context, tx *db.Tx, l Link) (token string, err error) {
	l.Email = strings.ToLower(strings.TrimSpace(l.Email))
	if _, err = tx.Exec(ctx, `DELETE FROM sign_in_links WHERE expires_at<now()-interval '`+keepExpired+`'
 OR kind=$1 AND email=$2 AND coalesce(user_id,'')=$3 AND coalesce(invitation_id,'')=$4`, l.Kind, l.Email, l.UserID, l.InvitationID); err != nil {
		return "", err
	}
	token = credentials.Token()
	_, err = tx.Exec(ctx, `INSERT INTO sign_in_links(token_hash,kind,email,user_id,invitation_id,mailed,created_by,expires_at,name,password_hash,browser_hash,resets_factor)
 VALUES($1,$2,$3,nullif($4,''),nullif($5,''),$6,$7,$8,$9,nullif($10,''),$11,$12)`,
		credentials.Hash(token), l.Kind, l.Email, l.UserID, l.InvitationID, l.Mailed, l.CreatedBy, l.ExpiresAt, l.Name, l.PasswordHash, l.Browser, l.ResetsFactor)
	return token, err
}

// ReadTx says what a link is for, with its row locked.
func ReadTx(ctx context.Context, tx *db.Tx, token string) (Link, error) {
	var l Link
	var live bool
	err := tx.QueryRow(ctx, `SELECT kind,email,coalesce(user_id,''),coalesce(invitation_id,''),mailed,created_by,expires_at,name,coalesce(password_hash,''),browser_hash,resets_factor,expires_at>now()
 FROM sign_in_links WHERE token_hash=$1 FOR UPDATE`, credentials.Hash(token)).
		Scan(&l.Kind, &l.Email, &l.UserID, &l.InvitationID, &l.Mailed, &l.CreatedBy, &l.ExpiresAt, &l.Name, &l.PasswordHash, &l.Browser, &l.ResetsFactor, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return Link{}, ErrInvalid
	}
	if err == nil && !live {
		return Link{}, ErrExpired
	}
	return l, err
}

// TakeTx uses the link up.
func TakeTx(ctx context.Context, tx *db.Tx, token string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM sign_in_links WHERE token_hash=$1`, credentials.Hash(token))
	if err == nil && tag.RowsAffected() != 1 {
		return ErrInvalid
	}
	return err
}

// FailTx counts a wrong password typed for a link; the fifth ends the link.
func FailTx(ctx context.Context, tx *db.Tx, token string) error {
	_, err := tx.Exec(ctx, `UPDATE sign_in_links SET failed_attempts=failed_attempts+1,
 expires_at=CASE WHEN failed_attempts+1>=$2 THEN now() ELSE expires_at END WHERE token_hash=$1`, credentials.Hash(token), credentials.MaxFailures)
	return err
}
