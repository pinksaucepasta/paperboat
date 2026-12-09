package storedfiles

import (
	"bytes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"

	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

const manifestKeyInfo = "paperboat.files.stored-manifest-key/1"

// manifestCipher derives Km from the content key K, so a viewer granted only Km
// can read file names but never the file contents.
func manifestCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	derived, err := hkdf.Key(sha256.New, key, nil, manifestKeyInfo, 32)
	if err != nil {
		return nil, err
	}
	defer clear(derived)
	return newCipher(derived)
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
	aead, err := manifestCipher(key)
	if err != nil {
		return nil, "", err
	}
	plain, err := json.Marshal(files)
	if err != nil {
		return nil, "", err
	}
	// Trailing spaces round the length up to 1 KiB, so the ciphertext size hides the exact name lengths.
	padded := min((len(plain)+1023)/1024*1024, wire.MaxSealedManifestBytes-aead.NonceSize()-aead.Overhead())
	plain = append(plain, bytes.Repeat([]byte{' '}, max(0, padded-len(plain)))...)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, "", err
	}
	sealed = aead.Seal(nonce, nonce, plain, manifestAD(id))
	if len(sealed) > wire.MaxSealedManifestBytes {
		return nil, "", ErrInvalid
	}
	return sealed, digest(sealed), nil
}

// OpenManifest checks the ciphertext against the digest the key seal binds before
// decrypting, then decodes strictly (only padding may follow the list).
func OpenManifest(id, manifestDigest string, sealed, key []byte) ([]wire.File, error) {
	if !validContext(id, manifestDigest) || len(sealed) > wire.MaxSealedManifestBytes || digest(sealed) != manifestDigest {
		return nil, ErrInvalid
	}
	aead, err := manifestCipher(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrInvalid
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], manifestAD(id))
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

// validFiles checks count, sizes and hashes. Names are checked once, by the
// receiver's Create, for the OS that stores them.
func validFiles(files []wire.File) error {
	if len(files) < 1 || len(files) > wire.MaxFiles {
		return ErrInvalid
	}
	for _, file := range files {
		hash, err := hex.DecodeString(file.SHA256)
		if file.Size < 0 || err != nil || len(hash) != 32 || hex.EncodeToString(hash) != file.SHA256 {
			return ErrInvalid
		}
	}
	return nil
}
