package environmente2ee

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestVaultPasskeyOpensOnlyItsOwnVault(t *testing.T) {
	ctx := context.Background()
	v := newTestVault(t, false)
	prf := bytes.Repeat([]byte{7}, 32)
	p, err := NewVaultPasskey(ctx, v.Head, v.Password, v.Envelope, "Y3JlZGVudGlhbC1vbmUtMQ", prf)
	if err != nil {
		t.Fatal(err)
	}
	if payload, err := OpenPasskeyVault(ctx, v.Head, p, prf, v.Envelope); err != nil || !bytes.Equal(payload, v.Payload) {
		t.Fatalf("the passkey did not give what the password gives: %v", err)
	}
	if _, err := NewVaultPasskey(ctx, v.Head, []byte("wrong"), v.Envelope, p.ID, prf); !errors.Is(err, ErrVaultUnlock) {
		t.Fatalf("a wrong password added a passkey: %v", err)
	}
	if _, err := NewVaultPasskey(ctx, v.Head, v.Password, v.Envelope, p.ID, nil); err == nil {
		t.Fatal("a passkey without a PRF value was wrapped")
	}

	changed := bytes.Clone(p.Salt)
	changed[0] ^= 1
	otherPRF := bytes.Repeat([]byte{8}, 32)
	second, err := NewVaultPasskey(ctx, v.Head, v.Password, v.Envelope, "Y3JlZGVudGlhbC10d28tMg", otherPRF)
	if err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() ([]byte, error){
		"another passkey's value": func() ([]byte, error) { return OpenPasskeyVault(ctx, v.Head, p, otherPRF, v.Envelope) },
		"another passkey's ID": func() ([]byte, error) {
			moved := p
			moved.ID = second.ID
			return OpenPasskeyVault(ctx, v.Head, moved, prf, v.Envelope)
		},
		"another passkey's wrap": func() ([]byte, error) {
			moved := p
			moved.WrappedKey = second.WrappedKey
			return OpenPasskeyVault(ctx, v.Head, moved, prf, v.Envelope)
		},
		"a changed salt": func() ([]byte, error) {
			moved := p
			moved.Salt = changed
			return OpenPasskeyVault(ctx, v.Head, moved, prf, v.Envelope)
		},
		"another account's vault": func() ([]byte, error) {
			other := newTestVault(t, false)
			return OpenPasskeyVault(ctx, other.Head, p, prf, other.Envelope)
		},
		"another account": func() ([]byte, error) {
			head := v.Head
			head.AccountID = "account_2"
			return OpenPasskeyVault(ctx, head, p, prf, v.Envelope)
		},
	} {
		if payload, err := open(); !errors.Is(err, ErrVaultUnlock) || payload != nil {
			t.Errorf("%s opened the vault: %v", name, err)
		}
	}
	// The wrap itself is bound to the account: the same passkey and value under another account give another key.
	head := v.Head
	head.AccountID = "account_2"
	if _, public, err := derivePasskey(head, p, prf); err != nil || bytes.Equal(public, p.PublicKey) {
		t.Fatalf("the key does not depend on the account: %v", err)
	}
}

func TestNewPasswordIsWrappedOnlyForPasskeysTheVaultSigned(t *testing.T) {
	ctx := context.Background()
	v := newTestVault(t, false)
	prf := bytes.Repeat([]byte{7}, 32)
	p, err := NewVaultPasskey(ctx, v.Head, v.Password, v.Envelope, "Y3JlZGVudGlhbC1vbmUtMQ", prf)
	if err != nil {
		t.Fatal(err)
	}
	password := []byte("a new password")
	protection, err := ReplaceVaultPassword(ctx, v.Head, v.Protection, password)
	if err != nil {
		t.Fatal(err)
	}
	next := v.Head
	next.Generation++
	next.ID = DocumentID{}
	raw, head, err := SealProtectedVault(ctx, next, v.Head.ID, protection, v.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPasskeyVault(ctx, head, p, prf, raw); !errors.Is(err, ErrVaultUnlock) {
		t.Fatalf("the old wrap opened the vault of a new password: %v", err)
	}
	forged := p
	forged.Name = "Mac"
	_, forged.PublicKey, err = derivePasskey(v.Head, p, bytes.Repeat([]byte{9}, 32)) // a key the server's holder chose
	if err != nil {
		t.Fatal(err)
	}
	var refused *VaultPasskeyError
	if wrapped, err := RewrapVaultPasskeys(ctx, head, protection, password, []VaultPasskey{p, forged}); !errors.As(err, &refused) || refused.Name != "Mac" || wrapped != nil {
		t.Fatalf("a swapped public key: wrapped for %d passkeys, %v", len(wrapped), err)
	}
	wrapped, err := RewrapVaultPasskeys(ctx, head, protection, password, []VaultPasskey{p})
	if err != nil || len(wrapped) != 1 {
		t.Fatalf("wrapped for %d passkeys: %v", len(wrapped), err)
	}
	if payload, err := OpenPasskeyVault(ctx, head, wrapped[0], prf, raw); err != nil || !bytes.Equal(payload, v.Payload) {
		t.Fatalf("the passkey does not open the vault after a new password: %v", err)
	}
}
