package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
)

// keptVault is what the worker hands back to open the vault again after a page load: the vault as the server holds it
// now, and the keys the worker sealed with this browser's own key (console/public/environment-vault/worker.js).
type keptVault struct {
	Vault vaultState `json:"vault"`
	Keys  []byte     `json:"keys"`
}

// keep returns the open vault's keys for the worker to seal. main_js.go gives it to the worker alone: it is no action, so
// no request from the page reaches it.
func (e *engine) keep() ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.raw) == 0 || e.pendingRaw != nil {
		return nil, env.ErrInvalid
	}
	return e.keys.MarshalBinary()
}

// restore opens the vault with keys that were kept, and only if they are this vault's own.
func (e *engine) restore(input []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var kept keptVault
	if json.Unmarshal(input, &kept) != nil {
		return env.ErrInvalid
	}
	defer clear(kept.Keys)
	head, raw, err := kept.Vault.verified()
	if err != nil {
		return err
	}
	protection, err := env.PasswordVaultProtection(raw)
	if err != nil {
		return err
	}
	keys, err := env.ParseVaultKeys(kept.Keys)
	if err != nil {
		return err
	}
	writer := ed25519.NewKeyFromSeed(keys.WriterSeed)
	defer clear(writer)
	if !bytes.Equal(writer.Public().(ed25519.PublicKey), protection.WriterPublic) {
		keys.Clear()
		return env.ErrInvalid
	}
	e.clear()
	e.keys, e.head, e.raw = keys, head, raw
	return nil
}
