package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"reflect"
	"strings"
	"testing"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// An unlocked vault reads the names of exactly the stored requests whose grant names this account and verifies under
// the source machine's key; every other row stays encrypted, and a locked worker reads none.
func TestStoredNamesOpenOnlyVerifiedGrantsForThisAccount(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	sharing, err := hybridkemtest.KeyOf(e.keys.SharingPrivate)
	if err != nil {
		t.Fatal(err)
	}
	writer, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(message []byte) []byte { return ed25519.Sign(signer, message) }
	files := []wire.File{{Basename: "report.pdf", Size: 3, SHA256: strings.Repeat("0a", 32)}}
	seal := func(id, account string) storedManifest {
		key := bytes.Repeat([]byte{7}, 32)
		sealed, digest, err := storedmanifest.SealManifest(id, files, key)
		if err != nil {
			t.Fatal(err)
		}
		km, err := storedmanifest.ManifestKey(key)
		if err != nil {
			t.Fatal(err)
		}
		grant, err := env.SealStoredManifestGrant(ctx, env.StoredManifestGrantClaims{RequestID: id, ManifestDigest: digest,
			AccountID: account, SharingPublic: sharing.Public, WriterPublic: writer}, km, sign)
		if err != nil {
			t.Fatal(err)
		}
		return storedManifest{RequestID: id, ManifestDigest: digest, SealedManifest: sealed, Grant: grant, WriterPublic: writer}
	}
	good := seal("request_good", v.Account)
	foreign := seal("request_foreign", "account-other")
	tampered := seal("request_tampered", v.Account)
	tampered.SealedManifest = bytes.Clone(tampered.SealedManifest)
	tampered.SealedManifest[len(tampered.SealedManifest)-1] ^= 1
	forged := seal("request_forged", v.Account)
	forged.WriterPublic = bytes.Repeat([]byte{9}, 32)
	out, err := e.run(ctx, request{Action: "stored-names", StoredManifests: []storedManifest{good, foreign, tampered, forged}})
	if err != nil {
		t.Fatal(err)
	}
	names := out.(map[string]any)["names"].(map[string][]wire.File)
	if len(names) != 1 || !reflect.DeepEqual(names["request_good"], files) {
		t.Fatalf("names opened outside their verified grant: %+v", names)
	}
	if _, err := e.run(ctx, request{Action: "lock"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "stored-names", StoredManifests: []storedManifest{good}}); err == nil {
		t.Fatal("a locked worker read stored names")
	}
}
