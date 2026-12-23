package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// PLAN F21-13 (#16): a signed machine or helper proof with a nonce is used once. The nonce is
// reserved until the proof expires; a second use is a replay. GET/HEAD are not reserved. A request
// with an Idempotency-Key (which Go's transport re-sends after a dropped connection) is reserved
// too, together with that key: a re-send with the same key and proof is accepted (the handler's
// idempotency store answers it), but the same proof with another key or none is a replay. The proof
// does not sign the key, so letting any key skip the reservation let a captured proof be replayed.
// A proof without a nonce is refused. Every verifier of a machine or helper proof uses this one
// implementation (controlplane and the machine-control renewal). The table is unlogged (migration 750): a database crash
// forgets the reservations of the last minute.

type idempotencyKeyCtx struct{}

// WithResendableRequest records the request's Idempotency-Key for proof nonce reservation.
func WithResendableRequest(ctx context.Context, idempotencyKey string) context.Context {
	return context.WithValue(ctx, idempotencyKeyCtx{}, idempotencyKey)
}

var proofNoncePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// ReserveProofNonce records signer's nonce until expires. It reports false for a missing or malformed nonce
// or one seen before (a replay), unless the earlier use carried the same Idempotency-Key.
func (d *DB) ReserveProofNonce(ctx context.Context, signer, nonce, method string, expires time.Time) (bool, error) {
	if nonce == "" {
		return false, nil
	}
	if method == http.MethodGet || method == http.MethodHead {
		return true, nil
	}
	if !proofNoncePattern.MatchString(nonce) {
		return false, nil
	}
	key, _ := ctx.Value(idempotencyKeyCtx{}).(string)
	// '#' never appears in a valid nonce, so a binding row can't be claimed as a nonce. Only this proof's rows are
	// touched: concurrent requests of one signer that each deleted its expired nonces deadlocked (support_fb7b442e).
	// PruneProofNonces bounds the table.
	values := []string{nonce}
	if key != "" {
		sum := sha256.Sum256([]byte(key))
		// The key binding row comes first, so a same-key re-send that finds the nonce taken also finds its binding. Both
		// rows are one statement: every signed request of every machine waited for two commits.
		values = []string{nonce + "#" + hex.EncodeToString(sum[:]), nonce}
	}
	rows, err := d.pool.Query(ctx, `INSERT INTO paperboat.proof_nonces(signer,nonce,expires_at) SELECT $1,v,$3 FROM unnest($2::text[]) WITH ORDINALITY AS u(v,n) ORDER BY n
 ON CONFLICT DO NOTHING RETURNING nonce`, signer, values, expires)
	if err != nil {
		return false, err
	}
	inserted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	firstUse := slices.Contains(inserted, nonce)
	keySeenBefore := key != "" && !slices.Contains(inserted, values[0])
	return firstUse || keySeenBefore, nil
}

// PruneProofNonces deletes reservations past their proof's expiry. It skips rows another transaction
// holds, so overlapping prunes (two server instances during a rollout) never wait on each other.
func (d *DB) PruneProofNonces(ctx context.Context) error {
	_, err := d.SQL().ExecContext(ctx, `DELETE FROM paperboat.proof_nonces WHERE (signer,nonce) IN (SELECT signer,nonce FROM paperboat.proof_nonces WHERE expires_at<now() FOR UPDATE SKIP LOCKED)`)
	return err
}
