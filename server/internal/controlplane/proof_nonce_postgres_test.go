package controlplane

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"net/http"
	"testing"
	"time"
)

// F21-13 (#16): a proof nonce is used once until the proof expires; GET/HEAD are not reserved;
// a keyed re-send is accepted only with the same Idempotency-Key, and a proof without a nonce is refused.
func TestProofNonceIsUsedOnce(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	s := NewEnrollmentService(store, nil, nil, "https://api.example.test", "proof-nonce-encryption-key")
	signer := fmt.Sprintf("machine:nonce_test_%d", time.Now().UnixNano())
	expires := time.Now().Add(time.Minute)
	nonce := "n0nce-abcdefghijklmnop"
	if err := s.reserveProofNonce(ctx, signer, nonce, http.MethodPost, time.Now(), expires); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if err := s.reserveProofNonce(ctx, signer, nonce, http.MethodPost, time.Now(), expires); !errors.Is(err, ErrHelperProof) {
		t.Fatalf("replay: %v", err)
	}
	if err := s.reserveProofNonce(ctx, signer+"_other", nonce, http.MethodPost, time.Now(), expires); err != nil {
		t.Fatalf("same nonce, other signer: %v", err)
	}
	if err := s.reserveProofNonce(ctx, signer, nonce, http.MethodGet, time.Now(), expires); err != nil {
		t.Fatalf("GET re-send refused: %v", err)
	}
	// The proof does not sign the Idempotency-Key: adding a key to a used proof is still a replay.
	if err := s.reserveProofNonce(db.WithResendableRequest(ctx, "fresh-key-1"), signer, nonce, http.MethodPost, time.Now(), expires); !errors.Is(err, ErrHelperProof) {
		t.Fatalf("replay with a new Idempotency-Key: %v", err)
	}
	keyed := "keyed-n0nce-abcdefghij"
	withKey := db.WithResendableRequest(ctx, "retry-key-A")
	if err := s.reserveProofNonce(withKey, signer, keyed, http.MethodPost, time.Now(), expires); err != nil {
		t.Fatalf("first keyed use: %v", err)
	}
	if err := s.reserveProofNonce(withKey, signer, keyed, http.MethodPost, time.Now(), expires); err != nil {
		t.Fatalf("re-send with the same Idempotency-Key refused: %v", err)
	}
	for name, c := range map[string]context.Context{"other key": db.WithResendableRequest(ctx, "retry-key-B"), "no key": ctx} {
		if err := s.reserveProofNonce(c, signer, keyed, http.MethodPost, time.Now(), expires); !errors.Is(err, ErrHelperProof) {
			t.Fatalf("keyed proof replayed with %s: %v", name, err)
		}
	}
	if err := s.reserveProofNonce(ctx, signer, "short", http.MethodPost, time.Now(), expires); !errors.Is(err, ErrHelperProof) {
		t.Fatalf("malformed nonce: %v", err)
	}
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		if err := s.reserveProofNonce(db.WithResendableRequest(ctx, "k"), signer, "", method, time.Now(), expires); ProofRejectionReason(err) != "proof_nonce_missing" || !errors.Is(err, ErrHelperProof) {
			t.Fatalf("%s proof without a nonce: %v", method, err)
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.proof_nonces SET expires_at=now()-interval '1 second' WHERE signer=$1`, signer); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneProofNonces(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.proof_nonces WHERE signer=$1`, signer).Scan(&left); err != nil || left != 0 {
		t.Fatalf("pruned: %d %v", left, err)
	}
}

// Support support_fb7b442e (2026-11-05 12:08:16Z): two concurrent signed requests of one edge each
// deleted the signer's expired nonces and deadlocked (503 carrier_unavailable). Reserving a nonce
// touches only its own row, so a lock another transaction holds on any other row never blocks it.
func TestProofNonceReserveLocksOnlyItsOwnRowPostgres(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	s := NewEnrollmentService(store, nil, nil, "https://api.example.test", "proof-nonce-encryption-key")
	signer := fmt.Sprintf("helper:nonce_lock_%d", time.Now().UnixNano())
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.proof_nonces(signer,nonce,expires_at) VALUES($1,'expired-nonce-abcdefgh',now()-interval '1 second')`, signer); err != nil {
		t.Fatal(err)
	}
	holder, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, `SELECT 1 FROM paperboat.proof_nonces WHERE signer=$1 FOR UPDATE`, signer); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.reserveProofNonce(bounded, signer, "fresh-nonce-abcdefghij", http.MethodPost, time.Now(), time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("reserve while another row of the signer is locked: %v", err)
	}
	// Pruning skips a locked row instead of waiting for it, so concurrent prunes never deadlock either.
	if err := s.PruneProofNonces(bounded); err != nil {
		t.Fatalf("prune while a row is locked: %v", err)
	}
}

// A database crash empties the unlogged record of used nonces. A proof signed before it could have been used already, so it
// is refused, but not as a rejected machine (401 signs a machine out); one signed after it is accepted.
func TestProofSignedBeforeADatabaseCrashIsRefusedPostgres(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	s := NewEnrollmentService(store, nil, nil, "https://api.example.test", "proof-nonce-encryption-key")
	signer := fmt.Sprintf("machine:nonce_crash_%d", time.Now().UnixNano())
	signed := time.Now().Add(-time.Second)
	use := func(nonce string, issued time.Time) error {
		return s.reserveProofNonce(ctx, signer, nonce, http.MethodPost, issued, issued.Add(time.Minute))
	}
	if err := use("before-crash-abcdefgh", signed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `UPDATE paperboat.proof_nonces_since SET since='-infinity'`)
	})
	if _, err := store.SQL().ExecContext(ctx, `TRUNCATE paperboat.proof_nonces,paperboat.proof_nonces_since`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the first request starts the record again, the second finds it
		if err := use("before-crash-abcdefgh", signed); !errors.Is(err, db.ErrProofBeforeRecord) || errors.Is(err, ErrHelperProof) {
			t.Fatalf("a proof used before the crash: %v", err)
		}
	}
	after := time.Now().Add(time.Second)
	if err := use("after-crash-abcdefghi", after); err != nil {
		t.Fatalf("a proof signed after the crash: %v", err)
	}
	if err := use("after-crash-abcdefghi", after); !errors.Is(err, ErrHelperProof) {
		t.Fatalf("its replay: %v", err)
	}
}
