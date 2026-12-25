package environmente2ee

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

func TestStoredManifestGrantOpensOnlyForItsAccount(t *testing.T) {
	ctx := context.Background()
	writer, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(signer)
	sign := func(message []byte) []byte { return ed25519.Sign(signer, message) }
	km := bytes.Repeat([]byte{0x5a}, 32)
	digest := strings.Repeat("ab", 32)
	vault, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c := StoredManifestGrantClaims{RequestID: "request_stored", ManifestDigest: digest, AccountID: "account_viewer",
		SharingPublic: vault.Public, WriterPublic: writer}
	raw, err := SealStoredManifestGrant(ctx, c, km, sign)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, km) || len(raw) > storedfiles.MaxSealedKeyBytes {
		t.Fatal("grant leaked the key or exceeded its wire limit")
	}
	opened, err := OpenStoredManifestGrant(ctx, raw, writer, vault.Private, c.RequestID, digest, c.AccountID)
	if err != nil || !bytes.Equal(opened, km) {
		t.Fatal("the viewer's vault did not open the manifest key", err)
	}
	for _, wrong := range []struct {
		name, request, digest, account string
		private, writer                []byte
	}{
		{"request", "request_other", digest, c.AccountID, vault.Private, writer},
		{"manifest", c.RequestID, strings.Repeat("cd", 32), c.AccountID, vault.Private, writer},
		{"account", c.RequestID, digest, "account_other", vault.Private, writer},
		{"vault-key", c.RequestID, digest, c.AccountID, other.Private, writer},
		{"sender", c.RequestID, digest, c.AccountID, vault.Private, bytes.Repeat([]byte{9}, 32)},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			if got, err := OpenStoredManifestGrant(ctx, raw, wrong.writer, wrong.private, wrong.request, wrong.digest, wrong.account); !errors.Is(err, ErrInvalid) {
				clear(got)
				t.Fatal("grant opened outside its authenticated context", err)
			}
		})
	}
	tampered := bytes.Clone(raw)
	tampered[len(tampered)-1] ^= 1
	if got, err := OpenStoredManifestGrant(ctx, tampered, writer, vault.Private, c.RequestID, digest, c.AccountID); err == nil {
		clear(got)
		t.Fatal("tampered signature accepted")
	}
	if _, err := SealStoredManifestGrant(ctx, c, km, func([]byte) []byte { return make([]byte, 64) }); !errors.Is(err, ErrInvalid) {
		t.Fatal("broken signer accepted", err)
	}

	// A machine's content-key envelope is a different domain: it never opens as a viewer grant, even when every
	// identifier and key lines up.
	machine, err := SealStoredFileKey(ctx, StoredFileClaims{RequestID: c.RequestID, ManifestDigest: digest,
		MachineID: c.AccountID, HostPublic: c.SharingPublic, WriterPublic: writer}, km, sign)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := OpenStoredManifestGrant(ctx, machine, writer, vault.Private, c.RequestID, digest, c.AccountID); !errors.Is(err, ErrInvalid) {
		clear(got)
		t.Fatal("content-key envelope accepted as a manifest grant", err)
	}
	if got, err := OpenStoredFileKey(ctx, raw, writer, vault.Private, c.RequestID, digest, c.AccountID); !errors.Is(err, ErrInvalid) {
		clear(got)
		t.Fatal("manifest grant accepted as a content-key envelope", err)
	}
}
