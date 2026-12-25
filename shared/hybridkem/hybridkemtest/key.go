// Package hybridkemtest gives tests a recipient to seal to.
package hybridkemtest

import (
	"bytes"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
)

// Key is a recipient's key pair.
type Key struct{ Private, Public []byte }

// NewKey makes a recipient.
func NewKey() (Key, error) {
	private, err := hybridkem.NewPrivateKey()
	if err != nil {
		return Key{}, err
	}
	return KeyOf(private)
}

// KeyOf is the recipient whose private key is private.
func KeyOf(private []byte) (Key, error) {
	public, err := hybridkem.PublicKey(private)
	return Key{Private: private, Public: public}, err
}

// Public is the n-th recipient's public key, the same in every run.
func Public(n byte) []byte {
	key, err := KeyOf(bytes.Repeat([]byte{n}, hybridkem.PrivateKeySize))
	if err != nil {
		panic(err)
	}
	return key.Public
}
