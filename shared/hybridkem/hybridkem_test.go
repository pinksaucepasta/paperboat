package hybridkem

import (
	"bytes"
	"testing"
)

func pair(t *testing.T) (private, public []byte) {
	t.Helper()
	private, err := NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	if public, err = PublicKey(private); err != nil {
		t.Fatal(err)
	}
	return private, public
}

// The sizes other packages and the database are built on are the ones the KEM gives.
func TestSizesAreTheKEMs(t *testing.T) {
	private, public := pair(t)
	sealed, err := Seal(public, []byte("info"), nil, []byte("secret"))
	if err != nil || len(private) != PrivateKeySize || len(public) != PublicKeySize || len(sealed) != Overhead+len("secret") {
		t.Fatalf("private %d, public %d, sealed %d, %v", len(private), len(public), len(sealed), err)
	}
	if PublicKeySize != 1216 || EncapsulatedSize != 1120 {
		t.Fatalf("the database's constraints expect 1216 and 1120, the KEM has %d and %d", PublicKeySize, EncapsulatedSize)
	}
}

// A sealed value opens for its recipient, with its info and aad, and in no other way.
func TestSealOpensOnlyForItsRecipient(t *testing.T) {
	private, public := pair(t)
	other, _ := pair(t)
	info, aad := []byte("info"), []byte("aad")
	sealed, err := Seal(public, info, aad, []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Open(private, info, aad, sealed); err != nil || string(got) != "secret" {
		t.Fatalf("the recipient could not open it: %v", err)
	}
	// Each half of the encapsulated key and the ciphertext count.
	for _, at := range []int{0, EncapsulatedSize - 1, len(sealed) - 1} {
		changed := bytes.Clone(sealed)
		changed[at] ^= 1
		if _, err := Open(private, info, aad, changed); err == nil {
			t.Errorf("opened with byte %d changed", at)
		}
	}
	for name, open := range map[string]func() ([]byte, error){
		"another key":  func() ([]byte, error) { return Open(other, info, aad, sealed) },
		"another info": func() ([]byte, error) { return Open(private, []byte("other"), aad, sealed) },
		"another aad":  func() ([]byte, error) { return Open(private, info, nil, sealed) },
		"cut short":    func() ([]byte, error) { return Open(private, info, aad, sealed[:Overhead-1]) },
	} {
		if _, err := open(); err == nil {
			t.Errorf("opened with %s", name)
		}
	}
}

// An X25519 key alone (the format before) and a low-order X25519 half are refused as recipients.
func TestValidPublicKeyRefusesWhatCannotBeSealedTo(t *testing.T) {
	_, public := pair(t)
	lowOrder := bytes.Clone(public)
	clear(lowOrder[PublicKeySize-x25519Size:])
	if !ValidPublicKey(public) || ValidPublicKey(public[PublicKeySize-x25519Size:]) || ValidPublicKey(lowOrder) || ValidPublicKey(nil) {
		t.Fatal("wrong answer for a recipient key")
	}
	if _, err := Seal(lowOrder, nil, nil, nil); err == nil {
		t.Fatal("sealed to a low-order key")
	}
}
