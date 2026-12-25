package environmente2ee

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// largestLayer is a delivery whose every field is as long as it may be.
func largestLayer() VaultLayerClaims {
	id := strings.Repeat("a", 128)
	return VaultLayerClaims{Issuer: strings.Repeat("i", 1024), RecipientAccount: id, MachineID: id, InstallationGeneration: MaximumContractInteger,
		HostKeyGeneration: MaximumContractInteger, HostPublic: hybridkemtest.Public(1), DeliveryGeneration: MaximumContractInteger, Previous: bytes.Repeat([]byte{1}, 32),
		FenceGeneration: MaximumContractInteger, WriterAccount: id, WriterVaultGeneration: MaximumContractInteger,
		Source: VaultLayerSource{WorkspaceID: id, OwnerKind: "personal", OwnerID: id, MachineID: id, KeyEpoch: MaximumContractInteger, Revision: MaximumContractInteger, Digest: bytes.Repeat([]byte{1}, 32)}}
}

// The server's limits for a whole team are built from these two bounds: one member or machine never exceeds them.
func TestTheLargestKeyDeliveriesFitTheirBounds(t *testing.T) {
	id, seed, key := strings.Repeat("a", 128), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	grant, err := SealTeamGrant(t.Context(), TeamGrantClaims{Issuer: strings.Repeat("i", 1024), TeamID: id, TeamEpoch: MaximumContractInteger,
		MembershipGeneration: MaximumContractInteger, SenderAccount: id, RecipientAccount: id, RecipientVaultGeneration: MaximumContractInteger,
		RecipientSharingPublic: hybridkemtest.Public(1), OperationID: id}, key, seed)
	if err != nil {
		t.Fatal(err)
	}
	layer, err := SealVaultScopeKey(t.Context(), largestLayer(), seed, key)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"team grant": grant.Raw, "machine delivery": layer.Raw} {
		var e vaultDeliveryEnvelope
		if err := decodeCanonical(raw, vaultprotocol.MaximumKeyDeliveryBytes, &e); err != nil || len(e.Claims) > vaultprotocol.MaximumDeliveryClaimsBytes {
			t.Errorf("%s: %d bytes, claims %d: %v", name, len(raw), len(e.Claims), err)
		}
	}
	if _, err := ParseVaultLayer(layer.Raw, layer.Claims.WriterPublic); err != nil {
		t.Error(err)
	}
}

// What was sealed to an X25519 key is refused by name, however well it is signed.
func TestTheFormatBeforeHybridKeysIsRefusedWithItsReason(t *testing.T) {
	writer := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{2}, 32))
	claims := largestLayer()
	claims.Domain, claims.Version, claims.HostPublic = "paperboat.environment.host-layer", 1, make([]byte, 32)
	raw, err := encode(claims)
	if err != nil {
		t.Fatal(err)
	}
	e := vaultDeliveryEnvelope{Claims: raw, Enc: make([]byte, 32), Ciphertext: make([]byte, 48)}
	e.Signature = ed25519.Sign(writer, deliverySignature(claims.Domain, e))
	old, err := encode(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseVaultLayer(old, writer.Public().(ed25519.PublicKey)); !errors.Is(err, ErrOldFormat) || !errors.Is(err, ErrInvalid) {
		t.Errorf("old delivery: %v", err)
	}

	keys, err := NewVaultKeys()
	if err != nil {
		t.Fatal(err)
	}
	defer keys.Clear()
	head := VaultHead{Issuer: "https://control.example", AccountID: "account_1", Generation: 1}
	protection, err := NewVaultProtection(t.Context(), head, []byte("a password for the test"), nil, keys.WriterSeed)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := keys.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	vault, _, err := SealProtectedVault(t.Context(), head, DocumentID{}, protection, payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope, body, header := decodeTestEnvelope(t, vault)
	header.Version = vaultprotocol.FormatVersion - 1
	if body.Header, err = encode(header); err != nil {
		t.Fatal(err)
	}
	if envelope.Body, err = encode(body); err != nil {
		t.Fatal(err)
	}
	if vault, err = encode(envelope); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InspectPasswordVault(vault); !errors.Is(err, ErrOldFormat) {
		t.Errorf("old password vault: %v", err)
	}
	if len(body.PasswordWrap) != hybridkem.Overhead+32 {
		t.Errorf("wrapped vault key: %d bytes", len(body.PasswordWrap))
	}
}
