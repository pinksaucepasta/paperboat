package windowsopenssh

import (
	"crypto/ed25519"
	cryptorand "crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testQualificationSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}
