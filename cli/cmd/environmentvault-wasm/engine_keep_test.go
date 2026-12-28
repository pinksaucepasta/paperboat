package main

import (
	"context"
	"encoding/json"
	"testing"
)

// Keys kept from an open vault open that vault again in a new worker, and no other one; the page cannot ask for them.
func TestKeptKeysOpenOnlyTheirOwnVault(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	keys, err := e.keep()
	if err != nil {
		t.Fatal(err)
	}
	input := func(v vaultState, keys []byte) []byte {
		raw, err := json.Marshal(keptVault{Vault: v, Keys: keys})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	next := &engine{}
	defer next.clear()
	if err := next.restore(input(v, keys)); err != nil {
		t.Fatal(err)
	}
	if _, err := next.run(ctx, request{Action: "record-names", Vault: v}); err != nil {
		t.Fatalf("the restored vault is not open: %v", err)
	}
	other, o := initialized(t)
	defer other.clear()
	locked := &engine{}
	if err := locked.restore(input(o, keys)); err == nil || len(locked.raw) != 0 {
		t.Fatal("keys of one vault opened another")
	}
	if _, err := locked.keep(); err == nil {
		t.Fatal("a locked vault gave keys")
	}
	for _, action := range []string{"keep", "restore"} {
		if _, err := e.run(ctx, request{Action: action, Vault: v}); err == nil {
			t.Fatalf("a page can ask for %q", action)
		}
	}
}

// A vault that changed elsewhere locks this browser; a read that was sent before this browser's own change does not.
func TestAChangedVaultSaysItIsLocked(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	if _, err := e.run(ctx, request{Action: "password", Vault: v, Password: "a new password"}); err != nil {
		t.Fatal(err)
	}
	next := stateFrom(t, e.pendingRaw)
	elsewhere := &engine{}
	defer elsewhere.clear()
	if _, err := elsewhere.run(ctx, request{Action: "unlock", Vault: v, Password: "browser password"}); err != nil {
		t.Fatal(err)
	}
	if err := elsewhere.current(next); err != errVaultChanged {
		t.Fatalf("a newer vault: %v", err)
	}
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	if err := e.current(v); err == nil || err == errVaultChanged {
		t.Fatalf("an older read: %v", err)
	}
}
