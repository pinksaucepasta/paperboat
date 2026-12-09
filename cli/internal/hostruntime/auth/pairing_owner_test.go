package auth

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// The elevated installer trusts the pairing token's account only from the server's current, signed statement about
// that very token.
func TestVerifiedPairingOwnerAcceptsOnlyTheServersStatementForThisToken(t *testing.T) {
	const token = "pbe_install_token"
	sum := sha256.Sum256([]byte(token))
	now := time.Now()
	good := wire.PairingOwnerClaims{TokenSHA256: hex.EncodeToString(sum[:]), AccountID: "user_1", Email: "ada@example.test", IssuedAt: now.Unix(), ExpiresAt: now.Add(4 * time.Minute).Unix()}
	other := good
	other.TokenSHA256 = hex.EncodeToString(make([]byte, 32))
	expired := good
	expired.IssuedAt, expired.ExpiresAt = now.Add(-time.Hour).Unix(), now.Add(-time.Hour+time.Minute).Unix()
	_, attacker, _ := ed25519.GenerateKey(nil)
	cases := map[string]struct {
		signed string
		want   error
	}{
		"another token's statement": {authtest.Sign(authtest.Signer, authtest.KeyID, wire.PairingOwnerType, other), ErrPairingOwnerToken},
		"an expired statement":      {authtest.Sign(authtest.Signer, authtest.KeyID, wire.PairingOwnerType, expired), wire.ErrExpired},
		"another key":               {authtest.Sign(attacker, authtest.KeyID, wire.PairingOwnerType, good), &Error{Code: SignatureInvalid}},
		"a CA set's type":           {authtest.Sign(authtest.Signer, authtest.KeyID, wire.CASetType, good), &Error{Code: AlgorithmInvalid}},
	}
	for name, tc := range cases {
		_, err := VerifiedPairingOwner(t.Context(), authtest.NewKeys(), tc.signed, token, now)
		var code *Error
		if want, ok := tc.want.(*Error); ok {
			if !errors.As(err, &code) || code.Code != want.Code {
				t.Errorf("%s: %v", name, err)
			}
		} else if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	claims, err := VerifiedPairingOwner(t.Context(), authtest.NewKeys(), authtest.Sign(authtest.Signer, authtest.KeyID, wire.PairingOwnerType, good), " "+token+"\n", now)
	if err != nil || claims.AccountID != "user_1" {
		t.Fatalf("the statement for this token: %+v %v", claims, err)
	}
}
