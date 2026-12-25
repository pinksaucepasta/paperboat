package environment

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

type VaultScopeState = vaultprotocol.VaultScopeState
type VaultScopePut = vaultprotocol.VaultScopePut
type VaultTeamCreate = vaultprotocol.VaultTeamCreate
type VaultTeamMember = vaultprotocol.VaultTeamMember
type VaultTeamState = vaultprotocol.VaultTeamState
type VaultMemberGrant = vaultprotocol.VaultMemberGrant
type VaultTeamRotate = vaultprotocol.VaultTeamRotate
type VaultGrantState = vaultprotocol.VaultGrantState
type VaultSharingState = vaultprotocol.VaultSharingState
type VaultPersonalReset = vaultprotocol.VaultPersonalReset
type VaultPersonalScopes = vaultprotocol.VaultPersonalScopes
type VaultPersonalRotate = vaultprotocol.VaultPersonalRotate
type VaultScopeDocument = vaultprotocol.VaultScopeDocument
type VaultPersonalScopeStage = vaultprotocol.VaultPersonalScopeStage
type VaultRecordReplacement = vaultprotocol.VaultRecordReplacement

const MaximumVaultScopeBytes = vaultprotocol.MaximumScopeBytes + 2048
const MaximumTeamGrantBytes = vaultprotocol.MaximumKeyDeliveryBytes

// MaximumVaultRecordsBodyBytes is the largest body that writes a place's records or stages their new key.
const MaximumVaultRecordsBodyBytes = vaultprotocol.MaximumRecordsBytes + (MaximumVaultScopeBytes*8+5)/6 + 4096

func MaximumVaultTeamMembers() int { return limits.Teams().VaultMembers }

// maximumVaultGrantsListed bounds the team grants one account lists at once (unchanged by the team size).
const maximumVaultGrantsListed = 128

// MaximumVaultTeamRotateBodyBytes is the largest POST teams/{id}/rotate body: every field at its protocol
// maximum, base64url without padding, plus JSON quoting. 88,436,501 B (~84.3 MiB) for 10,000 members.
func MaximumVaultTeamRotateBodyBytes() int {
	members := MaximumVaultTeamMembers()
	return members*((MaximumTeamGrantBytes*8+5)/6+3) + // grant_envelopes
		members*(maximumIdentifierBytes+3) + // remove_account_ids
		(MaximumVaultScopeBytes*8+5)/6 + // scope_envelope
		(MaximumPasswordVaultBytes*8+5)/6 + // vault_envelope
		vaultprotocol.MaximumRecordsBytes + // records
		4096 // field names, counters, operation id, brackets
}

const maximumIdentifierBytes = 128

type vaultScopeHeader struct {
	_                     struct{} `cbor:",toarray"`
	Domain                string
	Version               uint64
	Issuer                string
	OwnerKind             string
	OwnerID               string
	MachineID             string
	KeyEpoch              uint64
	Revision              uint64
	Previous              []byte
	WriterAccount         string
	WriterVaultGeneration uint64
	Nonce                 []byte
	WorkspaceID           string
}
type vaultScopeEnvelope struct {
	_          struct{} `cbor:",toarray"`
	Header     []byte
	Ciphertext []byte
	Signature  []byte
}
type parsedVaultScope struct {
	Header vaultScopeHeader
	State  VaultScopeState
	Raw    []byte
}
type vaultTeamGrantClaims struct {
	_                        struct{} `cbor:",toarray"`
	Domain                   string
	Version                  uint64
	Issuer                   string
	TeamID                   string
	TeamEpoch                uint64
	MembershipGeneration     uint64
	SenderAccount            string
	SenderWriterPublic       []byte
	RecipientAccount         string
	RecipientVaultGeneration uint64
	RecipientSharingPublic   []byte
	OperationID              string
}
type vaultTeamGrantEnvelope struct {
	_          struct{} `cbor:",toarray"`
	Claims     []byte
	Enc        []byte
	Ciphertext []byte
	Signature  []byte
}
type parsedVaultGrant struct {
	Claims vaultTeamGrantClaims
	State  VaultGrantState
	Raw    []byte
}

func decodeVaultCanonical(raw []byte, maximum int, out any) bool {
	if len(raw) == 0 || len(raw) > maximum || !canonical(raw) || strictDecoding.Unmarshal(raw, out) != nil {
		return false
	}
	encoded, err := canonicalEncoding.Marshal(out)
	return err == nil && bytes.Equal(raw, encoded)
}
func parseVaultScope(raw []byte, issuer string, writer PasswordVaultMetadata) (parsedVaultScope, error) {
	var env vaultScopeEnvelope
	var h vaultScopeHeader
	var out parsedVaultScope
	if !decodeVaultCanonical(raw, MaximumVaultScopeBytes, &env) || !decodeVaultCanonical(env.Header, 2048, &h) || h.Domain != "paperboat.environment.vault-scope" || h.Version != 1 || h.Issuer != issuer || !validIdentifier(h.WorkspaceID) || (h.OwnerKind == "team" && h.WorkspaceID != h.OwnerID) || !validIdentifier(h.OwnerID) || (h.OwnerKind != "personal" && h.OwnerKind != "team") || (h.MachineID != "" && !validIdentifier(h.MachineID)) || (h.OwnerKind == "team" && h.MachineID != "") || !validCounter(h.KeyEpoch) || !validCounter(h.Revision) || !validCounter(h.WriterVaultGeneration) || len(h.Previous) != 32 || (h.Revision == 1) != allZeroBytes(h.Previous) || len(h.Nonce) != 12 || len(env.Ciphertext) <= 16 || len(env.Ciphertext) > vaultprotocol.MaximumScopeBytes+16 || len(env.Signature) != 64 || h.WriterAccount != writer.Head.AccountID || h.WriterVaultGeneration > writer.Head.Generation {
		return out, ErrProtocolInvalid
	}
	message, err := canonicalEncoding.Marshal([]any{"paperboat.environment.vault-scope-signature", uint64(1), env.Header, env.Ciphertext})
	if err != nil || !ed25519.Verify(writer.WriterPublicKey[:], message, env.Signature) {
		return out, ErrProtocolSignature
	}
	digest := sha256.Sum256(raw)
	out = parsedVaultScope{Header: h, Raw: bytes.Clone(raw), State: VaultScopeState{WorkspaceID: h.WorkspaceID, WriterPublic: base64.RawURLEncoding.EncodeToString(writer.WriterPublicKey[:]), OwnerKind: h.OwnerKind, OwnerID: h.OwnerID, MachineID: h.MachineID, KeyEpoch: h.KeyEpoch, Revision: h.Revision, DocumentID: digestText(digest[:]), Envelope: base64.RawURLEncoding.EncodeToString(raw)}}
	return out, nil
}
func parseVaultGrant(raw []byte, issuer string, sender, recipient PasswordVaultMetadata) (parsedVaultGrant, error) {
	var env vaultTeamGrantEnvelope
	var c vaultTeamGrantClaims
	var out parsedVaultGrant
	if !decodeVaultCanonical(raw, MaximumTeamGrantBytes, &env) || !decodeVaultCanonical(env.Claims, vaultprotocol.MaximumDeliveryClaimsBytes, &c) || c.Domain != "paperboat.environment.team-grant" || c.Version != vaultprotocol.FormatVersion || c.Issuer != issuer || !validIdentifier(c.TeamID) || !validCounter(c.TeamEpoch) || !validCounter(c.MembershipGeneration) || c.SenderAccount != sender.Head.AccountID || !bytes.Equal(c.SenderWriterPublic, sender.WriterPublicKey[:]) || c.RecipientAccount != recipient.Head.AccountID || c.RecipientVaultGeneration != recipient.Head.Generation || !bytes.Equal(c.RecipientSharingPublic, recipient.SharingPublicKey[:]) || !validIdentifier(c.OperationID) || len(env.Enc) != hybridkem.EncapsulatedSize || len(env.Ciphertext) != 48 || len(env.Signature) != 64 {
		return out, ErrProtocolInvalid
	}
	message, err := canonicalEncoding.Marshal([]any{"paperboat.environment.team-grant-signature", uint64(vaultprotocol.FormatVersion), env.Claims, env.Enc, env.Ciphertext})
	if err != nil || !ed25519.Verify(sender.WriterPublicKey[:], message, env.Signature) {
		return out, ErrProtocolSignature
	}
	digest := sha256.Sum256(raw)
	out = parsedVaultGrant{Claims: c, Raw: bytes.Clone(raw), State: VaultGrantState{SenderWriterPublic: base64.RawURLEncoding.EncodeToString(sender.WriterPublicKey[:]), TeamID: c.TeamID, MembershipGeneration: c.MembershipGeneration, TeamEpoch: c.TeamEpoch, DocumentID: digestText(digest[:]), Envelope: base64.RawURLEncoding.EncodeToString(raw)}}
	return out, nil
}
