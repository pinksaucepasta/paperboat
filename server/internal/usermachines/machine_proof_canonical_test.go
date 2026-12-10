package usermachines

import (
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
)

// A machine-control proof has exactly one accepted spelling: its payload or signature with a CR/LF or a flipped unused
// trailing bit is the same bytes to a lenient decoder and is refused; the canonical proof verifies.
func TestVerifyMachineProofRefusesNonCanonicalBase64(t *testing.T) {
	privateKey := ed25519.NewKeyFromSeed([]byte(strings.Repeat("m", ed25519.SeedSize)))
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	machine := dbsqlc.UserMachine{ID: "mch_1", EnvironmentID: "env_1", InstallationGeneration: 3, PublicIdentityKey: sql.NullString{String: base64.RawURLEncoding.EncodeToString(privateKey.Public().(ed25519.PublicKey)), Valid: true}}
	body := []byte(`{}`)
	digest := sha256.Sum256(body)
	claims, err := json.Marshal(MachineProofClaims{MachineID: "mch_1", EnvironmentID: "env_1", InstallationGeneration: 3, OperationID: "operation_1", Method: "POST", Path: "/v1/x", BodySHA256: base64.RawURLEncoding.EncodeToString(digest[:]), IssuedAt: now, ExpiresAt: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	payload, signature := base64.RawURLEncoding.EncodeToString(claims), base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, claims))
	verify := func(payload, signature string) error {
		encoded, err := json.Marshal(machineProofEnvelope{Algorithm: "EdDSA", Payload: payload, Signature: signature})
		if err != nil {
			t.Fatal(err)
		}
		_, err = verifyMachineProof(machine, encoded, "POST", "/v1/x", body, now)
		return err
	}
	if err := verify(payload, signature); err != nil {
		t.Fatalf("canonical proof refused: %v", err)
	}
	signatures := base64urltest.NonCanonical(signature)
	if len(signatures) != 2 {
		t.Fatalf("signature has no unused trailing bits: %d variants", len(signatures))
	}
	for _, s := range signatures {
		if verify(payload, s) == nil {
			t.Fatalf("signature spelled %q accepted", s)
		}
	}
	for _, p := range base64urltest.NonCanonical(payload) {
		if verify(p, signature) == nil {
			t.Fatalf("payload spelled %q accepted", p)
		}
	}
}
