package selfhost

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/certrenewal"
)

const (
	usageKeyLifetime = 365 * 24 * time.Hour
	// maxUsageKeys bounds a node's valid usage keys, so a stolen credential cannot add them without end. A renewal leaves two.
	maxUsageKeys = 8
)

// UsageKeyAnswer tells a node about the key it signs usage reports with: Renew asks for a new public key at its next check-in, ID is
// the name the public key it sent has from now on.
type UsageKeyAnswer struct {
	Renew     bool   `json:"renew,omitempty"`
	ID        string `json:"id,omitempty"`
	PublicKey string `json:"public_key,omitempty"`
}

// UsageKeyCheck renews the usage key of the node credential belongs to, on the schedule of a certificate. current is the key the node
// signs with, next the public key it wants to go on with ("" is none); nil means nothing is due. The current key stays valid until a
// report signed with the new one has arrived (controlplane, verifyUsage), so a lost answer costs nothing: the node asks again.
func (s *Service) UsageKeyCheck(ctx context.Context, credential, current, next string) (_ *UsageKeyAnswer, returnErr error) {
	if len(credential) < 32 || len(credential) > 4096 {
		return nil, ErrUnauthorized
	}
	if current == "" || len(current) > 128 {
		return nil, ErrInvalid
	}
	now := s.now().UTC()
	// A key that starts in the future was made while this clock was wrong: until then every report signed with it is refused.
	due := func(notBefore, expires time.Time) bool {
		return notBefore.After(now) || !now.Before(expires.Add(-certrenewal.Margin(notBefore, expires)))
	}
	var node string
	var notBefore, expires sql.NullTime
	err := s.database.SQL().QueryRowContext(ctx, `SELECT i.node_id,k.not_before,k.expires_at FROM paperboat.selfhost_installations i
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.state<>'retired'
LEFT JOIN paperboat.control_usage_verification_keys k ON k.edge_node_id=i.node_id AND k.key_id=$2 AND k.revoked_at IS NULL
WHERE i.runtime_hash=$1 AND i.capability='tunnel' AND i.state='active' AND i.claim_complete AND (i.expires_at IS NULL OR i.expires_at>$3)`,
		digest(credential), current, now).Scan(&node, &notBefore, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if expires.Valid && !due(notBefore.Time, expires.Time) {
		return nil, nil
	}
	if next == "" {
		return &UsageKeyAnswer{Renew: true}, nil
	}
	public, err := publicKey(next)
	if err != nil {
		return nil, err
	}
	tx, err := s.database.SQL().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = withTransactionRollbackFailure("renew_usage_key", returnErr, tx.Rollback()) }()
	// Removing the installation and retiring the node update these rows: whichever ends first, a node that is gone gets no new key, and a
	// removal that ends second revokes it.
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT true FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
WHERE i.runtime_hash=$1 AND i.state='active' AND i.claim_complete AND (i.expires_at IS NULL OR i.expires_at>$2) AND n.state<>'retired'
FOR NO KEY UPDATE OF i,n`, digest(credential), now).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	var id string
	var revoked bool
	err = tx.QueryRowContext(ctx, `SELECT key_id,not_before,expires_at,revoked_at IS NOT NULL FROM paperboat.control_usage_verification_keys
WHERE edge_node_id=$1 AND public_key=$2 ORDER BY not_before DESC LIMIT 1`, node, []byte(public)).Scan(&id, &notBefore, &expires, &revoked)
	if err == nil {
		if revoked || due(notBefore.Time, expires.Time) {
			return &UsageKeyAnswer{Renew: true}, nil // a key is never given more time
		}
		return &UsageKeyAnswer{ID: id, PublicKey: next}, nil // the answer to the first try was lost
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var valid int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1 AND revoked_at IS NULL AND expires_at>$2`, node, now).Scan(&valid); err != nil {
		return nil, err
	}
	if valid >= maxUsageKeys {
		return nil, ErrLimit
	}
	id = "shu_" + randomIdentity()
	if err = storeUsageKey(ctx, tx, id, node, public, now, now.Add(usageKeyLifetime)); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	slog.Info("usage_key_renewed", "node", node, "key", id)
	return &UsageKeyAnswer{ID: id, PublicKey: next}, nil
}

func storeUsageKey(ctx context.Context, tx *sql.Tx, id, node string, public []byte, now, expires time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO paperboat.control_usage_verification_keys(key_id,edge_node_id,public_key,not_before,expires_at) VALUES($1,$2,$3,$4,$5)`,
		id, node, public, now.Add(-time.Minute), expires)
	return err
}
