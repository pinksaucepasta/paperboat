package controlplane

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

// nonCanonicalEnvelopes returns the envelope with its payload or its signature spelled non-canonically: the same
// bytes to a lenient base64url decoder, which accepted many spellings of one signed proof.
func nonCanonicalEnvelopes(t *testing.T, payload, signature string) [][2]string {
	t.Helper()
	signatures := base64urltest.NonCanonical(signature)
	if len(signatures) != 2 {
		t.Fatalf("signature %q has no unused trailing bits", signature)
	}
	var out [][2]string
	for _, p := range base64urltest.NonCanonical(payload) {
		out = append(out, [2]string{p, signature})
	}
	for _, s := range signatures {
		out = append(out, [2]string{payload, s})
	}
	return out
}

func TestProofEnvelopesRefuseNonCanonicalBase64(t *testing.T) {
	privateKey := ed25519.NewKeyFromSeed([]byte(strings.Repeat("p", ed25519.SeedSize)))
	publicKey := privateKey.Public().(ed25519.PublicKey)
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"edge_pool":"default"}`)
	bodyHash := sha256.Sum256(body)
	bodyDigest := base64.RawURLEncoding.EncodeToString(bodyHash[:])
	sign := func(claims any) (string, string) {
		payload, err := json.Marshal(claims)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(payload), base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, payload))
	}
	envelope := func(payload, signature string) []byte {
		encoded, err := json.Marshal(helperProofEnvelope{Algorithm: "EdDSA", Payload: payload, Signature: signature})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}

	t.Run("helper proof", func(t *testing.T) {
		payload, signature := sign(HelperProofClaims{HelperID: "hlp_1", EnvironmentID: "env_1", OperationID: "operation_1", Method: "POST", Path: "/v1/config/credentials", BodySHA256: bodyDigest, IssuedAt: now, ExpiresAt: now.Add(time.Minute)})
		verify := func(payload, signature string) error {
			_, err := verifyHelperProof(publicKey, envelope(payload, signature), "hlp_1", "env_1", "POST", "/v1/config/credentials", body, now)
			return err
		}
		if err := verify(payload, signature); err != nil {
			t.Fatalf("canonical proof refused: %v", err)
		}
		for _, v := range nonCanonicalEnvelopes(t, payload, signature) {
			if verify(v[0], v[1]) == nil {
				t.Fatalf("non-canonical proof accepted: payload %q signature %q", v[0], v[1])
			}
		}
	})

	t.Run("machine proof", func(t *testing.T) {
		machine := dbsqlc.UserMachine{ID: "mch_1", EnvironmentID: "env_1", InstallationGeneration: 3, PublicIdentityKey: sql.NullString{String: base64.RawURLEncoding.EncodeToString(publicKey), Valid: true}}
		payload, signature := sign(canonicalMachineProofClaims{MachineID: "mch_1", EnvironmentID: "env_1", InstallationGeneration: 3, OperationID: "operation_1", Method: "POST", Path: "/v1/x", BodySHA256: bodyDigest, IssuedAt: now, ExpiresAt: now.Add(time.Minute)})
		verify := func(payload, signature string) error {
			_, err := verifyCanonicalMachineProof(machine, envelope(payload, signature), "POST", "/v1/x", body, now)
			return err
		}
		if err := verify(payload, signature); err != nil {
			t.Fatalf("canonical proof refused: %v", err)
		}
		for _, v := range nonCanonicalEnvelopes(t, payload, signature) {
			if verify(v[0], v[1]) == nil {
				t.Fatalf("non-canonical proof accepted: payload %q signature %q", v[0], v[1])
			}
		}
	})

	t.Run("signed usage", func(t *testing.T) {
		start := time.Unix(1, 0).UTC()
		request := edgeUsageRequest{OperationID: "op_signed_01", Node: "node_1", Epoch: "epoch_1", Environment: "env_1", Route: "route_1", Revision: 2, Direction: "egress", Bytes: 42, Start: start, End: start.Add(time.Second)}
		payload, signature := sign(signedUsageDocument{OperationID: request.OperationID, Key: signedUsageKey{Node: request.Node, Epoch: request.Epoch, Environment: request.Environment, Route: request.Route, Direction: request.Direction, Revision: request.Revision}, Bytes: request.Bytes, Start: request.Start, End: request.End})
		verify := func(payload, signature string) error {
			return verifySignedUsageEnvelope(publicKey, signedUsageEnvelope{Algorithm: "EdDSA", KeyID: "usage-key-1", Payload: payload, Signature: signature}, request)
		}
		if err := verify(payload, signature); err != nil {
			t.Fatalf("canonical usage refused: %v", err)
		}
		for _, v := range nonCanonicalEnvelopes(t, payload, signature) {
			if verify(v[0], v[1]) == nil {
				t.Fatalf("non-canonical usage accepted: payload %q signature %q", v[0], v[1])
			}
		}
	})
}
