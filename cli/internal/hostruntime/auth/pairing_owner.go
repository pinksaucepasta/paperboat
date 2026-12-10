package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// ErrPairingOwnerToken means the server's statement is about another pairing token than the one this process holds.
var ErrPairingOwnerToken = errors.New("the server's pairing owner statement is for another install command")

// maxPairingOwnerToken bounds the statement (its claims are an account id, an email and a hash).
const maxPairingOwnerToken = 4 << 10

// VerifiedPairingOwner returns the account a pairing token enrols its machine into, from the server's signed statement
// (typ wire.PairingOwnerType, kid in the JWKS, strict claims, iat/exp at now) when it names token itself: the elevated
// installer pins that account before the token reaches the login user's process.
func VerifiedPairingOwner(ctx context.Context, keys KeySource, signed, token string, now time.Time) (wire.PairingOwnerClaims, error) {
	var claims wire.PairingOwnerClaims
	if len(signed) > maxPairingOwnerToken {
		return wire.PairingOwnerClaims{}, wire.ErrInvalidClaims
	}
	if err := VerifySigned(ctx, keys, 0, wire.PairingOwnerType, signed, maxPairingOwnerToken, &claims); err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	if err := claims.Check(now); err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(claims.TokenSHA256)) != 1 {
		return wire.PairingOwnerClaims{}, ErrPairingOwnerToken
	}
	return claims, nil
}
