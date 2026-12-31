package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
)

// A passkey is added with the password alone, also in a locked browser, opens the vault, and goes on opening it after a new
// password and after a recovery.
func TestPasskeyOpensTheVaultAcrossPasswords(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t) // its password: "browser password"
	defer e.clear()
	prf := func() []byte { return bytes.Repeat([]byte{7}, 32) } // the engine clears what it was given
	add := request{Action: "passkey-add", Vault: v, Password: "wrong", Passkey: env.VaultPasskey{ID: "cGFzc2tleQ"}, PRF: prf()}
	if _, err := e.run(ctx, add); err == nil {
		t.Fatal("a wrong password added a passkey to an open vault")
	}
	for password, right := range map[string]bool{"wrong": false, "browser password": true} {
		out, err := e.run(ctx, request{Action: "password-check", Vault: v, Password: password})
		if err != nil || out.(map[string]bool)["right"] != right {
			t.Fatalf("%q: %v %v", password, out, err)
		}
	}
	add.Password, add.PRF = "browser password", prf()
	out, err := e.run(ctx, add)
	if err != nil {
		t.Fatal(err)
	}
	passkey := out.(env.VaultPasskey)
	opens := func(v vaultState, passkey env.VaultPasskey, prf []byte) error {
		browser := &engine{}
		defer browser.clear()
		_, err := browser.run(ctx, request{Action: "passkey-unlock", Vault: v, Passkey: passkey, PRF: prf})
		if err == nil {
			_, err = browser.run(ctx, request{Action: "record-names", Vault: v})
		}
		return err
	}
	if err := opens(v, passkey, prf()); err != nil {
		t.Fatal(err)
	}
	if err := opens(v, passkey, bytes.Repeat([]byte{8}, 32)); err == nil || !strings.Contains(err.Error(), "can’t unlock your vault in this browser") {
		t.Fatalf("another passkey's value: %v", err)
	}
	for _, change := range []request{
		{Password: "second password"},
		{Password: "third password", EnableRecovery: true, Code: newCode(t, e)},
	} {
		change.Action, change.Vault, change.Passkeys = "password", v, []env.VaultPasskey{passkey}
		out, err := e.run(ctx, change)
		if err != nil {
			t.Fatal(err)
		}
		staged := out.(map[string]any)
		raw, err := decode(staged["envelope"].(string))
		if err != nil {
			t.Fatal(err)
		}
		v = stateFrom(t, raw)
		if _, err := e.run(ctx, request{Action: "commit", Vault: v}); err != nil {
			t.Fatal(err)
		}
		if err := opens(v, passkey, prf()); err == nil {
			t.Fatal("the old wrap opens the vault of a new password")
		}
		passkey = staged["passkeys"].([]env.VaultPasskey)[0]
		if err := opens(v, passkey, prf()); err != nil {
			t.Fatal(err)
		}
	}
}

func newCode(t *testing.T, e *engine) string {
	t.Helper()
	out, err := e.run(context.Background(), request{Action: "recovery-code"})
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]string)["code"]
}
