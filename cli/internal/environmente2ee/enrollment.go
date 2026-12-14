package environmente2ee

import (
	"crypto/ed25519"
	"crypto/sha256"
)

type EnrollmentRequest struct {
	AccountID           string
	OperationID         [16]byte
	SubjectKind         SubjectKind
	SubjectID           string
	SubjectGeneration   uint64
	KeyGeneration       uint64
	EndpointCertificate []byte
	SigningPublic       ed25519.PublicKey
	SigningKeyID        string
	RecipientPublic     []byte
	RecipientKeyID      string
	RequestExpiresAt    uint64
}

type EnrollmentChallengeContext struct {
	AccountID      string
	RequestID      string
	OperationID    [16]byte
	RecipientKeyID string
	RequestDigest  [sha256.Size]byte
}

const recoveryPrefix = "pb-env-recovery-v1-"
