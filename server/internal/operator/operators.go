package operator

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Operator management reads (admin only). They never return password hashes, TOTP secrets, recovery codes or
// invitation tokens; a session id is the hex SHA-256 of its token, which cannot be turned back into the token.

type OperatorSummary struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	Role        string `json:"role"`
	Status      string `json:"status"`
	MFAEnrolled bool   `json:"mfa_enrolled"`
	Invited     bool   `json:"invited"`
	Sessions    int64  `json:"live_sessions"`
	// LastSignInAt is absent once no session of theirs is kept.
	LastSignInAt *time.Time `json:"last_sign_in_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}
type OperatorPage struct {
	Counted
	Operators []OperatorSummary `json:"operators"`
	NextAfter string            `json:"next_after,omitempty"`
}
type OperatorSession struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	MFAPending bool      `json:"mfa_pending"`
}
type OperatorSessions struct {
	OperatorID string `json:"operator_id"`
	Email      string `json:"email"`
	Counted
	Sessions  []OperatorSession `json:"sessions"`
	NextAfter string            `json:"next_after,omitempty"`
}

func readOperators(ctx context.Context, tx *db.Tx, target, after string, limit int) (p OperatorPage, err error) {
	if target != "" {
		return p, ErrInvalid
	}
	p.Counted, p.Operators, p.NextAfter, err = newest(ctx, tx, rowSet{from: ` operator_accounts a WHERE true`}, "a.created_at", "a.id", `a.email,a.display_name,a.role,a.status,
 CASE WHEN a.user_id IS NULL THEN EXISTS(SELECT 1 FROM operator_totp t WHERE t.operator_id=a.id AND t.confirmed_at IS NOT NULL)
 ELSE EXISTS(SELECT 1 FROM user_totp t WHERE t.user_id=a.user_id AND t.confirmed_at IS NOT NULL) END,
 EXISTS(SELECT 1 FROM operator_invitations i WHERE i.operator_id=a.id AND i.expires_at>now()),
 (SELECT count(*) FROM operator_sessions s WHERE s.operator_id=a.id AND s.revoked_at IS NULL AND s.expires_at>now()),
 (SELECT max(s.created_at) FROM operator_sessions s WHERE s.operator_id=a.id AND NOT s.mfa_pending),a.created_at FROM p JOIN operator_accounts a ON a.id=p.id`, after, limit,
		func(v *OperatorSummary) []any {
			return []any{&v.ID, &v.Email, &v.Name, &v.Role, &v.Status, &v.MFAEnrolled, &v.Invited, &v.Sessions, &v.LastSignInAt, &v.CreatedAt}
		})
	return p, err
}

// readOperatorSessions pages the operator's live sessions; a session's id is the hex of its token's hash.
func readOperatorSessions(ctx context.Context, tx *db.Tx, id, after string, limit int) (p OperatorSessions, err error) {
	p.OperatorID = id
	if err = tx.QueryRow(ctx, `SELECT email FROM operator_accounts WHERE id=$1`, id).Scan(&p.Email); err != nil {
		return p, scanErr(err)
	}
	rows := rowSet{from: ` operator_sessions s WHERE s.revoked_at IS NULL AND s.expires_at>now()`}
	rows.and(`s.operator_id=?`, id)
	p.Counted, p.Sessions, p.NextAfter, err = newest(ctx, tx, rows, "s.created_at", "encode(s.token_hash,'hex')",
		`s.created_at,s.expires_at,s.mfa_pending FROM p JOIN operator_sessions s ON s.token_hash=decode(p.id,'hex')`, after, limit,
		func(v *OperatorSession) []any { return []any{&v.ID, &v.CreatedAt, &v.ExpiresAt, &v.MFAPending} })
	return p, err
}
