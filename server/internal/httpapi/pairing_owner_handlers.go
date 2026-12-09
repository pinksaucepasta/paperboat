package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type pairingOwnerLookup interface {
	PairingOwner(ctx context.Context, token string) (accountID, email string, err error)
}

type pairingOwnerSigner interface {
	SignPairingOwner(wire.PairingOwnerClaims) (string, error)
}

// userMachinePairingOwner answers, signed with the mint key, which account a pairing token enrols its machine into.
// The elevated installer asks before it hands the token to the login user's process and pins the account against
// the managed SSH CA set's owner_account_id. Only a holder of the token learns its owner.
func userMachinePairingOwner(machines pairingOwnerLookup, signer pairingOwnerSigner) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		if !decodeStrictJSON(w, r, &body) {
			return
		}
		token := strings.TrimSpace(body.Token)
		if token == "" || len(token) > 128 {
			writeError(w, r, http.StatusBadRequest, "enrollment_token_invalid", "This install command is invalid or revoked. Create a new install command.")
			return
		}
		accountID, email, err := machines.PairingOwner(r.Context(), token)
		if err != nil {
			if !writePairingRejection(w, r, err) {
				writeError(w, r, http.StatusServiceUnavailable, "pairing_owner_unavailable", "The install command's account could not be confirmed. Retry shortly.", err)
			}
			return
		}
		now := time.Now().UTC()
		sum := sha256.Sum256([]byte(token))
		signed, err := signer.SignPairingOwner(wire.PairingOwnerClaims{TokenSHA256: hex.EncodeToString(sum[:]), AccountID: accountID, Email: email, IssuedAt: now.Unix(), ExpiresAt: now.Add(wire.MaxPairingOwnerLifetime).Unix()})
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "pairing_owner_unavailable", "The install command's account could not be confirmed. Retry shortly.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"signed": signed}})
	}
}
