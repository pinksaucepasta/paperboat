// Package authtest signs test documents as the server's mint does (compact EdDSA JWT, header alg/typ/kid) and serves
// their key as the host's JWKS cache would, for tests of auth.VerifySigned's callers in other packages.
package authtest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"sync"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// KeyID names Signer in Keys.
const KeyID = "test-key"

// Signer is the test server's signing key.
var Signer = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

// Sign makes the compact JWT of claims under typ, signed by key as kid (server mint signClaims).
func Sign(key ed25519.PrivateKey, kid, typ string, claims any) string {
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "typ": typ, "kid": kid})
	if err != nil {
		panic(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		panic(err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(unsigned)))
}

// CASet is a CA set for machineID at generation, valid for an hour from now, owned by account user_1 (the claim
// requires an owner account).
func CASet(machineID string, generation, version uint64, keys, revoked []string) wire.CASetClaims {
	now := time.Now()
	return wire.CASetClaims{Type: wire.CASetClaimType, MachineID: machineID, MachineGeneration: generation, OwnerAccountID: Owner, Principal: "pb:" + machineID,
		Keys: keys, RevokedKeyIDs: revoked, Version: version, IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix()}
}

// Owner is the account CASet's sets belong to.
const Owner = "owner"

// SignCASet signs claims with Signer.
func SignCASet(claims wire.CASetClaims) string { return Sign(Signer, KeyID, wire.CASetType, claims) }

// Keys is a JWKS cache holding Signer; Refresh moves Pending in and counts calls.
type Keys struct {
	mu        sync.Mutex
	known     map[string]ed25519.PublicKey
	Pending   map[string]ed25519.PublicKey
	RefreshFn func() error
	Refreshes int
}

func NewKeys() *Keys {
	return &Keys{known: map[string]ed25519.PublicKey{KeyID: Signer.Public().(ed25519.PublicKey)}}
}

func (k *Keys) Lookup(_ context.Context, keyID string) (ed25519.PublicKey, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key, ok := k.known[keyID]
	return key, ok, nil
}

func (k *Keys) Refresh(context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.Refreshes++
	if k.RefreshFn != nil {
		if err := k.RefreshFn(); err != nil {
			return err
		}
	}
	for id, key := range k.Pending {
		k.known[id] = key
	}
	return nil
}
