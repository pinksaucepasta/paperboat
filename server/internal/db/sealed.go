package db

import (
	"bytes"
	"context"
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

// UnsealRules is a route's rules from its two columns: plain holds those of a row SealPlainRows has not reached.
func (s sealer) UnsealRules(sealed, plain []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return plain, nil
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

// UnsealRecipe is a recipe's file and its validated form; source and canonical hold those of a row SealPlainRows has
// not reached.
func (s sealer) UnsealRecipe(sealed []byte, source string, canonical []byte) (string, []byte, error) {
	if len(sealed) == 0 {
		return source, canonical, nil
	}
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

// sealBatch is how many rows one transaction of SealPlainRows holds.
const sealBatch = 200

// SealPlainRows encrypts the recipes and tunnel rules written before they were stored encrypted. `migrate` runs it once
// the previous server is gone; a repeat finds nothing to do.
func SealPlainRows(ctx context.Context, d *DB) error {
	for _, step := range []struct {
		what string
		run  func(context.Context, *Tx) (int, error)
	}{{"recipes", sealPlainRecipes}, {"tunnel rules", sealPlainRules}} {
		for {
			var sealed int
			err := d.InTx(ctx, func(ctx context.Context, tx *Tx) (err error) {
				sealed, err = step.run(ctx, tx)
				return err
			})
			if err != nil {
				return fmt.Errorf("encrypt stored %s: %w", step.what, err)
			}
			if sealed < sealBatch {
				break
			}
		}
	}
	return nil
}

func sealPlainRecipes(ctx context.Context, tx *Tx) (int, error) {
	rows, err := tx.Query(ctx, `SELECT id, source, canonical FROM recipes WHERE sealed IS NULL ORDER BY id LIMIT $1 FOR UPDATE`, sealBatch)
	if err != nil {
		return 0, err
	}
	type plain struct {
		id, source string
		canonical  []byte
	}
	var found []plain
	for rows.Next() {
		var one plain
		if err := rows.Scan(&one.id, &one.source, &one.canonical); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, one)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, one := range found {
		sealed, err := tx.SealRecipe(one.source, one.canonical)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE recipes SET sealed=$2, config_repository=coalesce(canonical->'config'->>'repository',''), source='', canonical='{}' WHERE id=$1`, one.id, sealed); err != nil {
			return 0, err
		}
	}
	return len(found), nil
}

func sealPlainRules(ctx context.Context, tx *Tx) (int, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil { // tunnel_routes triggers lock shared 443 names
		return 0, err
	}
	rows, err := tx.Query(ctx, `SELECT id, rewrite_rules FROM tunnel_routes WHERE rewrite_rules<>'{}'::jsonb ORDER BY id LIMIT $1 FOR UPDATE`, sealBatch)
	if err != nil {
		return 0, err
	}
	type plain struct {
		id    string
		rules []byte
	}
	var found []plain
	for rows.Next() {
		var one plain
		if err := rows.Scan(&one.id, &one.rules); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, one)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, one := range found {
		sealed, err := tx.SealRules(one.rules)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE tunnel_routes SET sealed_rules=$2, rewrite_rules='{}' WHERE id=$1`, one.id, sealed); err != nil {
			return 0, err
		}
	}
	return len(found), nil
}
