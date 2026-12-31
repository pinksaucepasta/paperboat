package environmentmanager

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// pb sets a new password without any passkey at hand: each opens the vault afterwards too, also when the answer was lost and
// the change finished later. For a public key the server swapped nothing is wrapped and nothing changes.
func TestNewPasswordFromPbKeepsPasskeys(t *testing.T) {
	ctx := context.Background()
	store := config.ProfileStore{Path: filepath.Join(shorttemp.Dir(t), "profiles.json"), Secrets: &secureMemoryStore{}}
	control := &vaultControl{store: store}
	v := PasswordVault{WorkspaceID: "personal", Client: control, Store: store, Issuer: "https://control.example", AccountID: "account_1"}
	code, err := environmente2ee.GenerateVaultRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	password := []byte("first password")
	if err := v.InitializeWithRecovery(ctx, password, code); err != nil {
		t.Fatal(err)
	}
	prfs := [][]byte{bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{8}, 32)}
	add := func(id string, prf []byte) {
		t.Helper()
		head, raw, err := v.current(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p, err := environmente2ee.NewVaultPasskey(ctx, head, password, raw, id, prf)
		if err != nil {
			t.Fatal(err)
		}
		p.Name = id
		control.passkeys = append(control.passkeys, p)
	}
	add("one", prfs[0])
	add("two", prfs[1])
	opens := func() {
		t.Helper()
		head, raw, err := v.current(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range control.passkeys {
			payload, err := environmente2ee.OpenPasskeyVault(ctx, head, p, prfs[i], raw)
			if err != nil {
				t.Fatalf("passkey %s: %v", p.ID, err)
			}
			clear(payload)
		}
	}
	opens()

	control.failAfterCommit = true
	if err := v.ChangePassword(ctx, []byte("second password")); err == nil {
		t.Fatal("a lost answer was not reported")
	}
	if err := v.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	opens()
	replacement, err := environmente2ee.GenerateVaultRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Recover(ctx, code, []byte("third password"), replacement); err != nil {
		t.Fatal(err)
	}
	opens()

	// The server puts another key pair's public key under the passkey's name.
	password = []byte("third password")
	honest, before := control.passkeys[0], control.state
	control.passkeys[0].PublicKey = control.passkeys[1].PublicKey
	var refused *environmente2ee.VaultPasskeyError
	for name, change := range map[string]func() error{
		"password": func() error { return v.ChangePassword(ctx, []byte("fourth password")) },
		"recover":  func() error { return v.Recover(ctx, replacement, []byte("fourth password"), code) },
	} {
		if err := change(); !errors.As(err, &refused) || refused.Name != "one" {
			t.Fatalf("%s with a swapped public key: %v", name, err)
		}
		local, err := store.LoadPasswordVault(v.Issuer, v.AccountID)
		if err != nil || local.Pending != nil || control.state != before {
			t.Fatalf("%s with a swapped public key changed something: %v", name, err)
		}
		local.Clear()
	}
	control.passkeys[0] = honest
	opens()
}

// A passkey added between reading them and the change: the server refuses, and the next try works.
func TestNewPasswordRefusedForANewPasskeyCanBeRepeated(t *testing.T) {
	ctx := context.Background()
	store := config.ProfileStore{Path: filepath.Join(shorttemp.Dir(t), "profiles.json"), Secrets: &secureMemoryStore{}}
	control := &vaultControl{store: store}
	late := &latePasskeys{vaultControl: control}
	v := PasswordVault{WorkspaceID: "personal", Client: late, Store: store, Issuer: "https://control.example", AccountID: "account_1"}
	password := []byte("first password")
	if err := v.InitializeWithRecovery(ctx, password, nil); err != nil {
		t.Fatal(err)
	}
	head, raw, err := v.current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := environmente2ee.NewVaultPasskey(ctx, head, password, raw, "one", bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	control.passkeys = []environmente2ee.VaultPasskey{p}
	late.hide = true
	if err := v.ChangePassword(ctx, []byte("second password")); !errors.Is(err, ErrVaultPasskeysChanged) {
		t.Fatalf("a passkey left out: %v", err)
	}
	late.hide = false
	if err := v.ChangePassword(ctx, []byte("second password")); err != nil {
		t.Fatalf("the next try: %v", err)
	}
}

type latePasskeys struct {
	*vaultControl
	hide bool
}

func (c *latePasskeys) VaultPasskeyKeys(ctx context.Context) ([]environmente2ee.VaultPasskey, error) {
	if c.hide {
		return nil, nil
	}
	return c.vaultControl.VaultPasskeyKeys(ctx)
}
