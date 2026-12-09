package recipeenv

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// proofRequest is the digest paperboatd passes on stdin to `pb daemon __userdir machine-proof`.
type proofRequest struct {
	OperationID string `json:"operation_id"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	BodySHA256  string `json:"body_sha256"`
}

// proofOutput is what the helper prints.
type proofOutput struct {
	Credential string `json:"credential"`
	Proof      []byte `json:"proof"`
}

type signedRequest struct {
	Credential string
	Proof      []byte
}

func bodyHash(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// UserSideMachineProof is `pb daemon __userdir machine-proof`, run as the login user (never root): it reads the
// machine identity in statedir.RuntimeDir() and signs the request paperboatd describes on stdin. It signs only the
// machine-recipe request with its fixed body, so paperboatd cannot use it to sign anything else as this machine.
func UserSideMachineProof(stdin []byte) ([]byte, error) {
	return userSideMachineProof(context.Background(), stdin, statedir.RuntimeDir(), serverclock.Now())
}

func userSideMachineProof(ctx context.Context, stdin []byte, stateRoot string, now time.Time) ([]byte, error) {
	if len(stdin) > 4<<10 {
		return nil, errors.New("machine proof request too large")
	}
	var request proofRequest
	decoder := json.NewDecoder(bytes.NewReader(stdin))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || decoder.More() {
		return nil, errors.New("machine proof request is invalid")
	}
	if request.Method != http.MethodPost || request.Path != Path || request.BodySHA256 != bodyHash(requestBody) || len(request.OperationID) < 8 || len(request.OperationID) > 128 {
		return nil, errors.New("machine proof request is not the machine recipe request")
	}
	clock := func() time.Time { return now }
	value, err := enrollment.LoadRuntimeIdentity(stateRoot, now.UTC())
	if err != nil {
		return nil, fmt.Errorf("this machine is not enrolled yet: %w", err)
	}
	proof, err := enrollment.ProofSource{StateRoot: stateRoot, Clock: clock}.Proof(ctx, request.OperationID, request.Method, request.Path, requestBody)
	if err != nil {
		return nil, err
	}
	return json.Marshal(proofOutput{Credential: value.Credential, Proof: proof})
}

// checkProofOutput validates the helper's output as root: bounded, a sane credential, and a proof signed by the
// bound identity key whose claims cover exactly this request and are current.
func checkProofOutput(output []byte, identityKey []byte, operationID string, now time.Time) (signedRequest, error) {
	if len(output) > maxProofOutput || len(identityKey) != ed25519.PublicKeySize {
		return signedRequest{}, errors.New("invalid helper output")
	}
	var out proofOutput
	if err := json.Unmarshal(output, &out); err != nil {
		return signedRequest{}, errors.New("invalid helper output")
	}
	if len(out.Credential) < 32 || len(out.Credential) > maxCredential || !headerSafe(out.Credential) || len(out.Proof) == 0 || len(out.Proof) > maxProof {
		return signedRequest{}, errors.New("invalid helper output")
	}
	var envelope struct {
		Algorithm string `json:"alg"`
		Payload   string `json:"payload"`
		Signature string `json:"signature"`
	}
	if err := json.Unmarshal(out.Proof, &envelope); err != nil || envelope.Algorithm != "EdDSA" {
		return signedRequest{}, errors.New("invalid proof")
	}
	payload, err := base64.RawURLEncoding.DecodeString(envelope.Payload)
	if err != nil {
		return signedRequest{}, errors.New("invalid proof")
	}
	signature, err := base64.RawURLEncoding.DecodeString(envelope.Signature)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(identityKey), payload, signature) {
		return signedRequest{}, errors.New("the proof is not signed by the bound machine identity")
	}
	var claims struct {
		OperationID string    `json:"operation_id"`
		Method      string    `json:"method"`
		Path        string    `json:"path"`
		BodySHA256  string    `json:"body_sha256"`
		ExpiresAt   time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return signedRequest{}, errors.New("invalid proof")
	}
	if claims.OperationID != operationID || claims.Method != http.MethodPost || claims.Path != Path || claims.BodySHA256 != bodyHash(requestBody) || !claims.ExpiresAt.After(now) {
		return signedRequest{}, errors.New("the proof does not cover this request")
	}
	return signedRequest{Credential: out.Credential, Proof: out.Proof}, nil
}

func headerSafe(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] <= ' ' || value[i] >= 0x7f {
			return false
		}
	}
	return true
}

func validMachineID(id string) bool {
	return id != "" && len(id) <= maxMachineID && headerSafe(id)
}

func decodePublicKey(text string) ([]byte, error) {
	key, err := decodeKey32(text)
	if err != nil {
		return nil, errors.New("invalid identity public key")
	}
	return key, nil
}

// decodeKey32 decodes a 32-byte key in any base64 alphabet, padded or not (ed25519 and X25519 public keys).
func decodeKey32(text string) ([]byte, error) {
	text = strings.TrimSpace(text)
	for _, encoding := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		if key, err := encoding.DecodeString(text); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	return nil, errors.New("invalid 32-byte key")
}
