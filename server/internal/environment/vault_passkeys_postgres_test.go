package environment

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// passkeyFixture is signed by the writer of the fixture vaults.
func passkeyFixture(t *testing.T, account, id, document string) VaultPasskeyAdd {
	t.Helper()
	p := VaultPasskeyAdd{DocumentID: document, ID: id, Name: " Mac ", Salt: bytes.Repeat([]byte{1}, 32), PublicKey: hybridkemtest.Public(91),
		WrappedKey: bytes.Repeat([]byte{3}, vaultprotocol.WrappedKeyBytes), Transports: []string{"internal"}}
	message, err := vaultprotocol.PasskeySignatureMessage(EncodeCanonical, "https://control.example", account, id, p.Salt, p.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	p.Signature = ed25519.Sign(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{11}, ed25519.SeedSize)), message)
	return p
}

func TestPostgresVaultPasskeys(t *testing.T) {
	f := newIsolationFixture(t)
	ctx, service := f.ctx, f.service
	owner, other := f.run+"_passkeys", f.run+"_stranger"
	for _, account := range []string{owner, other} {
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@vault.invalid','active')`, account)
	}
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, owner, other)
	})
	list := func(account string) VaultPasskeys {
		t.Helper()
		out, err := service.VaultPasskeys(ctx, account)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := func(what string, err, expected error) {
		t.Helper()
		if !errors.Is(err, expected) {
			t.Fatalf("%s: %v, want %v", what, err, expected)
		}
	}

	want("a passkey without a vault", service.AddVaultPasskey(ctx, owner, passkeyFixture(t, owner, "a", "")), ErrNotFound)
	first := passwordVaultFixture(t, "https://control.example", owner, 1, make([]byte, 32))
	head, err := service.PutPasswordVault(ctx, owner, first)
	if err != nil {
		t.Fatal(err)
	}
	if out := list(owner); len(out.Passkeys) != 0 || out.OfferAnswered {
		t.Fatalf("a new vault: %+v", out)
	}
	want("a passkey for another version of the vault", service.AddVaultPasskey(ctx, owner, passkeyFixture(t, owner, "a", "sha256:0")), ErrPasswordVaultConflict)
	short := passkeyFixture(t, owner, "a", head.DocumentID)
	short.WrappedKey = short.WrappedKey[1:]
	want("a short wrap", service.AddVaultPasskey(ctx, owner, short), ErrProtocolInvalid)
	// Not what the vault's writer signed: it would block every later password change.
	for name, change := range map[string]func(*VaultPasskeyAdd){
		"another public key": func(p *VaultPasskeyAdd) { p.PublicKey = hybridkemtest.Public(92) },
		"another salt":       func(p *VaultPasskeyAdd) { p.Salt = bytes.Repeat([]byte{4}, 32) },
		"another passkey":    func(p *VaultPasskeyAdd) { p.ID = "b" },
		"another account":    func(p *VaultPasskeyAdd) { p.Signature = passkeyFixture(t, other, "a", "").Signature },
		"no real signature":  func(p *VaultPasskeyAdd) { p.Signature = bytes.Repeat([]byte{2}, ed25519.SignatureSize) },
	} {
		p := passkeyFixture(t, owner, "a", head.DocumentID)
		change(&p)
		want(name, service.AddVaultPasskey(ctx, owner, p), ErrProtocolSignature)
	}
	for i := range MaximumVaultPasskeys {
		if err := service.AddVaultPasskey(ctx, owner, passkeyFixture(t, owner, fmt.Sprint("passkey-", i), head.DocumentID)); err != nil {
			t.Fatal(err)
		}
	}
	want("a sixth passkey", service.AddVaultPasskey(ctx, owner, passkeyFixture(t, owner, "passkey-6", head.DocumentID)), ErrVaultPasskeyLimit)
	want("the same passkey again", service.AddVaultPasskey(ctx, owner, passkeyFixture(t, owner, "passkey-1", head.DocumentID)), ErrVaultPasskeyKnown)
	if out := list(owner); len(out.Passkeys) != MaximumVaultPasskeys || !out.OfferAnswered || out.Passkeys[0].Name != "Mac" || out.Passkeys[0].LastUsedAt != nil {
		t.Fatalf("after adding: %+v", out)
	}

	// Another account sees none of them and changes none.
	if out := list(other); len(out.Passkeys) != 0 {
		t.Fatalf("another account's list: %+v", out)
	}
	want("another account renames", service.RenameVaultPasskey(ctx, other, "passkey-0", "Mine"), ErrNotFound)
	want("another account removes", service.RemoveVaultPasskey(ctx, other, "passkey-0"), ErrNotFound)
	want("another account uses", service.VaultPasskeyUsed(ctx, other, "passkey-0"), ErrNotFound)

	want("an empty name", service.RenameVaultPasskey(ctx, owner, "passkey-0", " "), ErrProtocolInvalid)
	if err := errors.Join(service.RenameVaultPasskey(ctx, owner, "passkey-0", "Work laptop"), service.VaultPasskeyUsed(ctx, owner, "passkey-0"),
		service.RemoveVaultPasskey(ctx, owner, "passkey-4")); err != nil {
		t.Fatal(err)
	}
	if out := list(owner).Passkeys; len(out) != 4 || out[0].Name != "Work laptop" || out[0].LastUsedAt == nil {
		t.Fatalf("after rename, use and remove: %+v", out)
	}

	// The vault is written again without a new password: every passkey stays as it is.
	digest := sha256.Sum256(first)
	second := passwordVaultFixtureWith(t, "https://control.example", owner, 2, digest[:], vaultFixtureOptions{recovery: true, recoveryEpoch: 2})
	if _, err := service.PutPasswordVault(ctx, owner, second); err != nil {
		t.Fatal(err)
	}
	if out := list(owner).Passkeys; len(out) != 4 {
		t.Fatalf("a new recovery code left %d passkeys", len(out))
	}
	if err := errors.Join(service.RemoveVaultPasskey(ctx, owner, "passkey-2"), service.RemoveVaultPasskey(ctx, owner, "passkey-3")); err != nil {
		t.Fatal(err)
	}
	// A new password comes with its wrap for every passkey, or changes nothing.
	digest = sha256.Sum256(second)
	third := passwordVaultFixtureWith(t, "https://control.example", owner, 3, digest[:], vaultFixtureOptions{recovery: true, recoveryEpoch: 2, passwordEpoch: 2, passwordSaltByte: 5})
	wrap := bytes.Repeat([]byte{9}, vaultprotocol.WrappedKeyBytes)
	_, err = service.PutPasswordVault(ctx, owner, third, VaultPasskeyWrap{ID: "passkey-0", WrappedKey: wrap})
	want("a new password that leaves a passkey out", err, ErrVaultPasskeysChanged)
	if out := list(owner).Passkeys; len(out) != 2 || bytes.Equal(out[0].WrappedKey, wrap) {
		t.Fatalf("a refused password changed the passkeys: %+v", out)
	}
	if _, err := service.PutPasswordVault(ctx, owner, third, VaultPasskeyWrap{ID: "passkey-0", WrappedKey: wrap}, VaultPasskeyWrap{ID: "passkey-1", WrappedKey: wrap}); err != nil {
		t.Fatal(err)
	}
	if out := list(owner).Passkeys; len(out) != 2 || !bytes.Equal(out[0].WrappedKey, wrap) || !bytes.Equal(out[1].WrappedKey, wrap) {
		t.Fatalf("after a new password: %+v", out)
	}
	var added, renamed, removed, leaking int
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type='vault.passkey_added'),count(*) FILTER (WHERE event_type='vault.passkey_renamed'),
 count(*) FILTER (WHERE event_type='vault.passkey_removed'),count(*) FILTER (WHERE metadata::text LIKE '%wrapped%' OR changes::text LIKE '%wrapped%')
 FROM paperboat.audit_events WHERE actor_user_id=$1`, owner).Scan(&added, &renamed, &removed, &leaking); err != nil {
		t.Fatal(err)
	}
	if added != 5 || renamed != 1 || removed != 3 || leaking != 0 {
		t.Fatalf("activity: %d added, %d renamed, %d removed, %d with key material", added, renamed, removed, leaking)
	}
}

func TestPostgresVaultPasskeyOfferIsAnsweredOnce(t *testing.T) {
	f := newIsolationFixture(t)
	owner := f.run + "_offer"
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@vault.invalid','active')`, owner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	if _, err := f.service.PutPasswordVault(f.ctx, owner, passwordVaultFixture(t, "https://control.example", owner, 1, make([]byte, 32))); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.service.AnswerVaultPasskeyOffer(f.ctx, owner); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := f.service.VaultPasskeys(f.ctx, owner); err != nil || !out.OfferAnswered || len(out.Passkeys) != 0 {
		t.Fatalf("after Not now: %+v %v", out, err)
	}
}
