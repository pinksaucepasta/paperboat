package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

// What people type secrets into (recipes, tunnel header rules) is stored encrypted with the server's encryption key, as
// GitHub tokens are. The key belongs to the store, so a query and its decryption stay together.

// SetEncryptionKey sets the key ring (newest first) that seals and opens those columns.
func (d *DB) SetEncryptionKey(key string) { d.sealer = sealer(key) }

type sealer string

var errNoEncryptionKey = errors.New("the server's encryption key is not configured")

func (s sealer) Seal(plaintext []byte) ([]byte, error) {
	if s == "" {
		return nil, errNoEncryptionKey
	}
	return secrets.EncryptBytes([]byte(s), plaintext)
}

func (s sealer) Unseal(ciphertext []byte) ([]byte, error) {
	if s == "" {
		return nil, errNoEncryptionKey
	}
	return secrets.DecryptBytes([]byte(s), ciphertext)
}

// SealRules is a route's stored rules: nil for none ("{}").
func (s sealer) SealRules(rules []byte) ([]byte, error) {
	if len(rules) == 0 || bytes.Equal(rules, []byte("{}")) {
		return nil, nil
	}
	return s.Seal(rules)
}

// UnsealRules is a route's rules, "{}" for none.
func (s sealer) UnsealRules(sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return []byte("{}"), nil
	}
	return s.Unseal(sealed)
}

type recipeContents struct {
	Source    string          `json:"source"`
	Canonical json.RawMessage `json:"canonical"`
}

// SealRecipe is a recipe's file as written and its validated form, in one ciphertext.
func (s sealer) SealRecipe(source string, canonical []byte) ([]byte, error) {
	raw, err := json.Marshal(recipeContents{source, canonical})
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	return s.Seal(raw)
}

// UnsealRecipe is a recipe's file and its validated form.
func (s sealer) UnsealRecipe(sealed []byte) (string, []byte, error) {
	raw, err := s.Unseal(sealed)
	if err != nil {
		return "", nil, err
	}
	defer clear(raw)
	var out recipeContents
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", nil, fmt.Errorf("stored recipe: %w", err)
	}
	return out.Source, out.Canonical, nil
}
