package recording

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"unicode/utf8"

	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// A share of one recording. Its link carries a random secret behind the "#", which a browser never sends; under keys
// derived from it the server stores this one recording's data key and its name, so the link opens this recording and
// nothing else, and the server opens none of it. The secret itself is sealed to the recording key, so whoever may
// replay the recording can copy its link again.
const (
	ShareSecretBytes = 32
	shareNonce       = 12

	shareSecretInfo = "paperboat recording share secret v1"
	shareKeyInfo    = "paperboat recording share key v1"
	shareNameInfo   = "paperboat recording share name v1"
)

// NewShare makes a share's secret and what the server stores for it, from the recording's sealed data key as the index
// carries it. name may be empty: the page then names the recording by its kind and start.
func NewShare(teamPrivateKey []byte, recordingID string, generation int64, keySealed []byte, name string) (secret []byte, keys wire.ShareKeys, err error) {
	sealed, err := ParseSealedKey(keySealed)
	if err != nil {
		return nil, keys, err
	}
	dataKey, err := OpenDataKey(teamPrivateKey, recordingID, generation, sealed)
	if err != nil {
		return nil, keys, err
	}
	defer clear(dataKey)
	public, err := PublicKey(teamPrivateKey)
	if err != nil {
		return nil, keys, err
	}
	secret = make([]byte, ShareSecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return nil, keys, err
	}
	if keys.SecretSealed, err = sealValue(shareSecretInfo, public, recordingID, generation, secret); err != nil {
		return nil, wire.ShareKeys{}, err
	}
	if keys.KeySealed, err = wrapShared(shareKeyInfo, secret, recordingID, generation, dataKey); err != nil {
		return nil, wire.ShareKeys{}, err
	}
	if name != "" {
		if keys.NameSealed, err = SealShareName(secret, recordingID, generation, name); err != nil {
			return nil, wire.ShareKeys{}, err
		}
	}
	return secret, keys, nil
}

// EncodeShareSecret is a secret as its link carries it behind the "#".
func EncodeShareSecret(secret []byte) string { return base64.RawURLEncoding.EncodeToString(secret) }

// OpenShareSecret opens a share's secret with the recording key.
func OpenShareSecret(teamPrivateKey []byte, recordingID string, generation int64, sealed []byte) ([]byte, error) {
	secret, err := openValue(shareSecretInfo, teamPrivateKey, recordingID, generation, sealed)
	if err != nil || len(secret) != ShareSecretBytes {
		return nil, ErrInvalid
	}
	return secret, nil
}

// SealShareName seals what the share's page calls the recording.
func SealShareName(secret []byte, recordingID string, generation int64, name string) ([]byte, error) {
	if !ValidName(name) {
		return nil, ErrInvalid
	}
	return wrapShared(shareNameInfo, secret, recordingID, generation, []byte(name))
}

// OpenShareName opens SealShareName's output.
func OpenShareName(secret []byte, recordingID string, generation int64, sealed []byte) (string, error) {
	name, err := unwrapShared(shareNameInfo, secret, recordingID, generation, sealed)
	if err != nil || !ValidName(string(name)) {
		return "", ErrInvalid
	}
	return string(name), nil
}

// NewShareReader reads the shared recording with its link's secret.
func NewShareReader(secret []byte, recordingID string, generation int64, keySealed []byte) (*Reader, error) {
	dataKey, err := unwrapShared(shareKeyInfo, secret, recordingID, generation, keySealed)
	if err != nil || len(dataKey) != dataKeyBytes {
		return nil, ErrInvalid
	}
	return &Reader{recordingID: recordingID, generation: generation, dataKey: dataKey}, nil
}

// ShareName is what a shared recording is called on its page: its name, else what ran in it, as one line of a name's
// length; empty when neither says anything.
func ShareName(name, command string) string {
	if name != "" {
		return name
	}
	line := strings.Join(strings.Fields(strings.Map(func(c rune) rune {
		if wire.Unprintable(c) {
			return ' '
		}
		return c
	}, command)), " ")
	for len(line) > MaxName {
		_, size := utf8.DecodeLastRuneInString(line)
		line = line[:len(line)-size]
	}
	return strings.TrimSpace(line)
}

func shareAEAD(purpose string, secret []byte) (cipher.AEAD, error) {
	if len(secret) != ShareSecretBytes {
		return nil, ErrInvalid
	}
	key, err := hkdf.Key(sha256.New, secret, nil, purpose, 32)
	if err != nil {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrInvalid
	}
	return cipher.NewGCM(block)
}

// wrapShared is a random nonce followed by AES-256-GCM under the key purpose derives from secret, bound to the recording.
func wrapShared(purpose string, secret []byte, recordingID string, generation int64, value []byte) ([]byte, error) {
	aead, err := shareAEAD(purpose, secret)
	if err != nil || recordingID == "" || generation < 1 {
		return nil, ErrInvalid
	}
	nonce := make([]byte, shareNonce, shareNonce+len(value)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	_, aad := sealedContext(purpose, recordingID, generation)
	return aead.Seal(nonce, nonce, value, aad), nil
}

func unwrapShared(purpose string, secret []byte, recordingID string, generation int64, sealed []byte) ([]byte, error) {
	aead, err := shareAEAD(purpose, secret)
	if err != nil || len(sealed) <= shareNonce {
		return nil, ErrInvalid
	}
	_, aad := sealedContext(purpose, recordingID, generation)
	value, err := aead.Open(nil, sealed[:shareNonce], sealed[shareNonce:], aad)
	if err != nil {
		return nil, ErrInvalid
	}
	return value, nil
}
