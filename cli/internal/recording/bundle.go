package recording

import (
	"crypto/ed25519"
	"strconv"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
)

// Bundle is one generation of the team recording key: the private key that opens recordings'
// data keys and the Ed25519 key that signs the next generation.
type Bundle struct {
	Private []byte // a hybridkem private key
	Signing []byte // Ed25519 private key, 64 bytes
}

const bundleBytes = hybridkem.PrivateKeySize + ed25519.PrivateKeySize

func bundleContext(teamID string, generation int64) (info, aad []byte) {
	return []byte("paperboat recording key bundle v2"), []byte(teamID + "\x00" + strconv.FormatInt(generation, 10))
}

// SealBundle seals generation's bundle to recipient: a viewer's vault sharing public key (a viewer's
// copy), or the next generation's recording public key (the chain link that opens older recordings).
func SealBundle(recipient []byte, teamID string, generation int64, bundle Bundle) ([]byte, error) {
	if len(bundle.Private) != hybridkem.PrivateKeySize || len(bundle.Signing) != ed25519.PrivateKeySize || teamID == "" || generation < 1 {
		return nil, ErrInvalid
	}
	info, aad := bundleContext(teamID, generation)
	plaintext := append(append(make([]byte, 0, bundleBytes), bundle.Private...), bundle.Signing...)
	defer clear(plaintext)
	sealed, err := hybridkem.Seal(recipient, info, aad, plaintext)
	if err != nil {
		return nil, ErrInvalid
	}
	return sealed, nil
}

// OpenBundle opens a sealed bundle with the recipient's private key.
func OpenBundle(recipientPrivate []byte, teamID string, generation int64, sealed []byte) (Bundle, error) {
	info, aad := bundleContext(teamID, generation)
	plaintext, err := hybridkem.Open(recipientPrivate, info, aad, sealed)
	if err != nil || len(plaintext) != bundleBytes {
		return Bundle{}, ErrInvalid
	}
	return Bundle{Private: plaintext[:hybridkem.PrivateKeySize:hybridkem.PrivateKeySize], Signing: plaintext[hybridkem.PrivateKeySize:]}, nil
}

// ChainLink is one rotation's sealed previous bundle, as the replay answer lists it.
type ChainLink struct {
	Generation     int64  // the generation whose public key it is sealed to
	SealedPrevious []byte // generation-1's bundle
}

// OpenRecordingKey returns the private key of generation want: the viewer's copy of
// generation have opened with the vault sharing key, then each chain link down to want.
func OpenRecordingKey(sharingPrivate []byte, teamID string, have int64, sealed []byte, chain []ChainLink, want int64) ([]byte, error) {
	bundle, err := OpenBundle(sharingPrivate, teamID, have, sealed)
	if err != nil || want < 1 || want > have {
		return nil, ErrInvalid
	}
	for generation := have; generation > want; generation-- {
		var link *ChainLink
		for i := range chain {
			if chain[i].Generation == generation {
				link = &chain[i]
			}
		}
		if link == nil {
			clear(bundle.Signing)
			return nil, ErrInvalid
		}
		previous, err := OpenBundle(bundle.Private, teamID, generation-1, link.SealedPrevious)
		clear(bundle.Private)
		clear(bundle.Signing)
		if err != nil {
			return nil, err
		}
		bundle = previous
	}
	clear(bundle.Signing)
	return bundle.Private, nil
}
