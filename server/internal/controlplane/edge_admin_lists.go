package controlplane

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

type SigningKey struct {
	mint.KeyState
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

type SigningKeyPage struct {
	Total int64        `json:"total"`
	Items []SigningKey `json:"items"`
}

// ListSigningKeys lists the mint's signing keys (from configuration) with their operator revocations.
// shortcut: one page; the set is bounded by the trust document's key cap (jwks.MaxKeys), page it if that cap grows.
func (s *EdgeService) ListSigningKeys(ctx context.Context, actorID string) (SigningKeyPage, error) {
	out := SigningKeyPage{Items: []SigningKey{}}
	if actorID == "" || s.signer == nil {
		return SigningKeyPage{}, invalidUsage("edge_admin_lists.go:87")
	}
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = SigningKeyPage{Items: []SigningKey{}}
		if err := requireActiveGlobalRole(ctx, tx, actorID, "admin"); err != nil {
			return err
		}
		revoked := map[string]SigningKey{}
		rows, err := tx.Query(ctx, `SELECT key_id,reason,revoked_at FROM control_signing_key_revocations`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v SigningKey
			var at time.Time
			if err := rows.Scan(&v.ID, &v.Reason, &at); err != nil {
				rows.Close()
				return errors.Join(err, rows.Err())
			}
			v.RevokedAt = &at
			revoked[v.ID] = v
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, k := range s.signer.KeyStates() {
			item := SigningKey{KeyState: k}
			if r, ok := revoked[k.ID]; ok {
				item.RevokedAt, item.Reason = r.RevokedAt, r.Reason
			}
			out.Items = append(out.Items, item)
		}
		out.Total = int64(len(out.Items))
		return nil
	})
	if err != nil {
		return SigningKeyPage{}, err
	}
	return out, nil
}
