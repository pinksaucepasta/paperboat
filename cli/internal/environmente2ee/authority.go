// Package environmente2ee is the cryptography of end-to-end encrypted ENV: the keys, the signed statements about them
// and the encrypted vaults.
package environmente2ee

import (
	"crypto/ed25519"
)

type RootKeys map[string]ed25519.PublicKey

type KeyBindingClaims struct {
	AccountID           string
	SubjectKind         SubjectKind
	SubjectID           string
	SubjectGeneration   uint64
	KeyGeneration       uint64
	EndpointCertificate []byte
	SigningPublic       ed25519.PublicKey
	SigningKeyID        string
	RecipientPublic     []byte
	RecipientKeyID      string
	NotBefore           uint64
	NotAfter            *uint64
	Serial              uint64
}

type KeyBinding struct {
	KeyBindingClaims
	RootKeyID string
	ID        DocumentID
	Raw       []byte
}

type ResetScope struct {
	Scope     ScopeKind
	MachineID string
}

type AuthorityClaims struct {
	AccountID    string
	Generation   uint64
	PreviousID   *DocumentID
	OperationID  [16]byte
	BindingBytes [][]byte
	ResetScopes  []ResetScope
}

type Authority struct {
	AuthorityClaims
	RootKeyID string
	ID        DocumentID
	Raw       []byte
	Bindings  []KeyBinding
}

func arrayAny(value any) ([]any, error) {
	v, ok := value.([]any)
	if !ok {
		return nil, ErrInvalid
	}
	return v, nil
}
