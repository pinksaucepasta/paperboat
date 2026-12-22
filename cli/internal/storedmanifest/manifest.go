// Package storedmanifest seals the file list of a send to a teammate. It has no host
// dependencies, so the browser ENV vault worker opens it with the same code.
package storedmanifest

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// ErrInvalid is storedfiles.ErrInvalid: one value for every stored-transfer refusal.
var ErrInvalid = errors.New("stored file metadata or ciphertext is invalid")

const (
	manifestKeyInfo    = "paperboat.files.stored-manifest-key/1"
	manifestCommitInfo = "paperboat.files.stored-manifest-commit/1"
	commitBytes        = 32
)

// ManifestKey derives Km from the content key K, so a viewer granted only Km
// can read file names but never the file contents.
func ManifestKey(key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	return hkdf.Key(sha256.New, key, nil, manifestKeyInfo, 32)
}

// commitment names Km in the sealed list. GCM alone lets one ciphertext open under two keys, and a sender must not show
// a recipient other names than the files the machine then accepts.
func commitment(manifestKey []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, manifestKey, nil, manifestCommitInfo, commitBytes)
}

func manifestAD(id string) []byte {
	data, _ := json.Marshal([]any{"paperboat.files.stored-manifest", 1, id})
	return data
}

// SealManifest encrypts the ordered file list for the request; the server keeps
// only the ciphertext and its digest, which every key seal and part binds.
func SealManifest(id string, files []wire.File, key []byte) (sealed []byte, manifestDigest string, err error) {
	if id == "" || len(id) > 256 || validFiles(files) != nil {
		return nil, "", ErrInvalid
	}
	manifestKey, err := ManifestKey(key)
	if err != nil {
		return nil, "", err
	}
	defer clear(manifestKey)
	aead, err := newCipher(manifestKey)
	if err != nil {
		return nil, "", err
	}
	commit, err := commitment(manifestKey)
	if err != nil {
		return nil, "", err
	}
	plain, err := json.Marshal(files)
	if err != nil {
		return nil, "", err
	}
	// Trailing spaces round the length up to 1 KiB, so the ciphertext size hides the exact name lengths.
	padded := min((len(plain)+1023)/1024*1024, wire.MaxSealedManifestBytes-wire.SealedManifestOverhead)
	plain = append(plain, bytes.Repeat([]byte{' '}, max(0, padded-len(plain)))...)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, "", err
	}
	sealed = aead.Seal(append(commit, nonce...), nonce, plain, manifestAD(id))
	if len(sealed) > wire.MaxSealedManifestBytes {
		return nil, "", ErrInvalid
	}
	return sealed, digest(sealed), nil
}

// OpenManifest checks the ciphertext against the digest the key seal binds before
// decrypting, then decodes strictly (only padding may follow the list).
func OpenManifest(id, manifestDigest string, sealed, key []byte) ([]wire.File, error) {
	derived, err := ManifestKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(derived)
	return OpenManifestWithKey(id, manifestDigest, sealed, derived)
}

// OpenManifestWithKey is OpenManifest for a viewer that holds only Km (a vault grant), not K.
func OpenManifestWithKey(id, manifestDigest string, sealed, manifestKey []byte) ([]wire.File, error) {
	if !validContext(id, manifestDigest) || len(sealed) > wire.MaxSealedManifestBytes || digest(sealed) != manifestDigest {
		return nil, ErrInvalid
	}
	aead, err := newCipher(manifestKey)
	if err != nil {
		return nil, err
	}
	commit, err := commitment(manifestKey)
	if err != nil {
		return nil, err
	}
	if len(sealed) < wire.SealedManifestOverhead || subtle.ConstantTimeCompare(commit, sealed[:commitBytes]) != 1 {
		return nil, ErrInvalid
	}
	nonce, ciphertext := sealed[commitBytes:commitBytes+aead.NonceSize()], sealed[commitBytes+aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, ciphertext, manifestAD(id))
	if err != nil {
		return nil, ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	var files []wire.File
	if err := decoder.Decode(&files); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return nil, ErrInvalid
	}
	if err := validFiles(files); err != nil {
		return nil, err
	}
	return files, nil
}

// validFiles checks count, sizes, hashes and names: the server sees none of them, and a viewer
// never reaches a receiver's Create, which adds the per-OS checks on a machine.
func validFiles(files []wire.File) error {
	if len(files) < 1 || len(files) > wire.MaxFiles {
		return ErrInvalid
	}
	for _, file := range files {
		name := file.Basename
		hash, err := hex.DecodeString(file.SHA256)
		if name == "" || name != strings.TrimSpace(name) || strings.ContainsAny(name, "/\\\x00\r\n") || len(name) > 255 ||
			file.Size < 0 || err != nil || len(hash) != 32 || hex.EncodeToString(hash) != file.SHA256 {
			return ErrInvalid
		}
	}
	return nil
}

func newCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func validContext(id, manifest string) bool {
	hash, err := hex.DecodeString(manifest)
	return id != "" && len(id) <= 256 && err == nil && len(hash) == 32 && hex.EncodeToString(hash) == manifest
}
