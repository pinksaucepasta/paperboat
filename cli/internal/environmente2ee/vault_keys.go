package environmente2ee

import (
	"crypto/rand"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// MaximumVaultTeams bounds the key inventory of a single user to 128 teams.
// It bounds decoding independently of the encrypted envelope byte limit.
const MaximumVaultTeams = 128

type VaultTeamKey struct {
	_                    struct{} `cbor:",toarray"`
	TeamID               string
	Epoch                uint64
	MembershipGeneration uint64
	Key                  []byte
}

// VaultKeys contains only ENV keys. Machine signing and transport private keys
// never enter this structure or the server-stored password envelope.
type VaultKeys struct {
	_                 struct{} `cbor:",toarray"`
	Domain            string
	Version           uint64
	PersonalEpoch     uint64
	PersonalKey       []byte
	SharingGeneration uint64
	SharingPrivate    []byte
	Teams             []VaultTeamKey
	WriterSeed        []byte
}

// The wire type has no BinaryMarshaler methods: encoding VaultKeys directly
// would recursively invoke MarshalBinary through the CBOR library.
type vaultKeysWire VaultKeys

func NewVaultKeys() (VaultKeys, error) {
	sharing, err := hybridkem.NewPrivateKey()
	if err != nil {
		return VaultKeys{}, err
	}
	keys := VaultKeys{Domain: "paperboat.environment.vault-keys", Version: vaultprotocol.FormatVersion, PersonalEpoch: 1, PersonalKey: make([]byte, 32), SharingGeneration: 1, SharingPrivate: sharing, Teams: []VaultTeamKey{}, WriterSeed: make([]byte, 32)}
	if _, err := rand.Read(keys.PersonalKey); err != nil {
		keys.Clear()
		return VaultKeys{}, err
	}
	if _, err := rand.Read(keys.WriterSeed); err != nil {
		keys.Clear()
		return VaultKeys{}, err
	}
	return keys, nil
}

func (k *VaultKeys) Clear() {
	clear(k.WriterSeed)
	clear(k.PersonalKey)
	clear(k.SharingPrivate)
	for i := range k.Teams {
		clear(k.Teams[i].Key)
	}
	*k = VaultKeys{}
}

// SharingPublic is what others seal to for this account.
func (k VaultKeys) SharingPublic() ([]byte, error) {
	public, err := hybridkem.PublicKey(k.SharingPrivate)
	if err != nil {
		return nil, ErrInvalid
	}
	return public, nil
}

func (k VaultKeys) valid() bool {
	if k.Domain != "paperboat.environment.vault-keys" || k.Version != vaultprotocol.FormatVersion ||
		k.PersonalEpoch == 0 || k.PersonalEpoch > MaximumContractInteger || len(k.PersonalKey) != 32 || allZero(k.PersonalKey) ||
		k.SharingGeneration == 0 || k.SharingGeneration > MaximumContractInteger || len(k.SharingPrivate) != hybridkem.PrivateKeySize || allZero(k.SharingPrivate) ||
		len(k.WriterSeed) != 32 || allZero(k.WriterSeed) || k.Teams == nil || len(k.Teams) > MaximumVaultTeams {
		return false
	}
	previous := ""
	for _, team := range k.Teams {
		if !validIdentifier(team.TeamID) || team.TeamID <= previous || team.Epoch == 0 || team.Epoch > MaximumContractInteger || team.MembershipGeneration == 0 || team.MembershipGeneration > MaximumContractInteger || len(team.Key) != 32 || allZero(team.Key) {
			return false
		}
		previous = team.TeamID
	}
	return true
}

func (k VaultKeys) MarshalBinary() ([]byte, error) {
	if !k.valid() {
		return nil, ErrInvalid
	}
	return encode(vaultKeysWire(k))
}

func ParseVaultKeys(raw []byte) (VaultKeys, error) {
	var wire vaultKeysWire
	err := decodeCanonical(raw, MaximumScopeBytes, &wire)
	keys := VaultKeys(wire)
	if err != nil || !keys.valid() {
		keys.Clear()
		return VaultKeys{}, ErrInvalid
	}
	return keys, nil
}
