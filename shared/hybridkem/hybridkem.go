// Package hybridkem is how Paperboat encrypts for a recipient what it stores: ENV vault keys, files that wait for a
// machine, recording keys, recipes and the backup bundle. It is HPKE (RFC 9180) with the post-quantum hybrid KEM
// MLKEM768-X25519 (X-Wing), HKDF-SHA256 and AES-256-GCM, all from the standard library. The KEM is named only here.
package hybridkem

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

const (
	x25519Size = 32
	tagSize    = 16

	// PrivateKeySize is a private key as it is stored: the seed both halves are derived from.
	PrivateKeySize = 32
	PublicKeySize  = mlkem.EncapsulationKeySize768 + x25519Size
	// EncapsulatedSize is what Seal puts before the ciphertext.
	EncapsulatedSize = mlkem.CiphertextSize768 + x25519Size
	// Overhead is how much longer Seal's output is than its plaintext.
	Overhead = EncapsulatedSize + tagSize
)

var (
	ErrPublicKey  = errors.New("invalid MLKEM768-X25519 public key")
	ErrPrivateKey = errors.New("invalid MLKEM768-X25519 private key")
	ErrOpen       = errors.New("the sealed value does not open with this key")
)

func kem() hpke.KEM { return hpke.MLKEM768X25519() }

func suite() (hpke.KDF, hpke.AEAD) { return hpke.HKDFSHA256(), hpke.AES256GCM() }

// NewPrivateKey makes a private key.
func NewPrivateKey() ([]byte, error) {
	seed := make([]byte, PrivateKeySize)
	_, err := rand.Read(seed)
	return seed, err
}

// DeriveKeyPair makes the key pair that secret input always gives (HPKE DeriveKeyPair).
func DeriveKeyPair(ikm []byte) (private, public []byte, err error) {
	key, err := kem().DeriveKeyPair(ikm)
	if err != nil {
		return nil, nil, err
	}
	if private, err = key.Bytes(); err != nil {
		return nil, nil, err
	}
	return private, key.PublicKey().Bytes(), nil
}

// PublicKey is the public half of private.
func PublicKey(private []byte) ([]byte, error) {
	key, err := kem().NewPrivateKey(private)
	if err != nil {
		return nil, ErrPrivateKey
	}
	return key.PublicKey().Bytes(), nil
}

// IsPair reports whether public is private's public half.
func IsPair(private, public []byte) bool {
	own, err := PublicKey(private)
	return err == nil && bytes.Equal(own, public)
}

// x25519Probe is any private key: a low-order public key fails with every one.
var x25519Probe, _ = ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{0x42}, x25519Size))

// ValidPublicKey reports whether something can be sealed to public.
func ValidPublicKey(public []byte) bool {
	if _, err := kem().NewPublicKey(public); err != nil {
		return false
	}
	// NewPublicKey accepts a low-order X25519 half; Seal refuses it, which is too late to find a bad member key.
	half, err := ecdh.X25519().NewPublicKey(public[mlkem.EncapsulationKeySize768:])
	if err != nil {
		return false
	}
	_, err = x25519Probe.ECDH(half)
	return err == nil
}

// KeyID names a public key: "envk_" and the RFC 7638 thumbprint of it as a JWK of type AKP.
func KeyID(public []byte) (string, error) {
	if len(public) != PublicKeySize {
		return "", ErrPublicKey
	}
	digest := sha256.Sum256([]byte(`{"alg":"MLKEM768-X25519","kty":"AKP","pub":"` + base64.RawURLEncoding.EncodeToString(public) + `"}`))
	return "envk_" + base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

// Seal encrypts plaintext so that only public's private key opens it, with the same info and aad. The result is the
// encapsulated key followed by the ciphertext.
func Seal(public, info, aad, plaintext []byte) ([]byte, error) {
	key, err := kem().NewPublicKey(public)
	if err != nil {
		return nil, ErrPublicKey
	}
	kdf, aead := suite()
	encapsulated, sender, err := hpke.NewSender(key, kdf, aead, info)
	if err != nil {
		return nil, err
	}
	ciphertext, err := sender.Seal(aad, plaintext)
	if err != nil {
		return nil, err
	}
	return append(encapsulated, ciphertext...), nil
}

// Open decrypts what Seal made.
func Open(private, info, aad, sealed []byte) ([]byte, error) {
	key, err := kem().NewPrivateKey(private)
	if err != nil {
		return nil, ErrPrivateKey
	}
	if len(sealed) < Overhead {
		return nil, ErrOpen
	}
	kdf, aead := suite()
	recipient, err := hpke.NewRecipient(sealed[:EncapsulatedSize], key, kdf, aead, info)
	if err != nil {
		return nil, ErrOpen
	}
	plaintext, err := recipient.Open(aad, sealed[EncapsulatedSize:])
	if err != nil {
		return nil, ErrOpen
	}
	return plaintext, nil
}
