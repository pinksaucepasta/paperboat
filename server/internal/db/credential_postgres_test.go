package db

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Every way to ask the database says which token or agent asks, and the next user of the same connection is not taken for it.
func TestEveryStatementOfARequestCarriesItsCredentialPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn, MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const ask = `SELECT coalesce(current_setting('paperboat.credential',true),'')`
	ways := map[string]func(context.Context) (string, error){
		"pool row": func(ctx context.Context) (got string, err error) {
			return got, store.Pool().QueryRow(ctx, ask).Scan(&got)
		},
		"pool rows": func(ctx context.Context) (got string, err error) {
			rows, err := store.Pool().Query(ctx, ask)
			if err != nil {
				return "", err
			}
			defer rows.Close()
			for rows.Next() {
				if err = rows.Scan(&got); err != nil {
					return "", err
				}
			}
			return got, rows.Err()
		},
		"sql row": func(ctx context.Context) (got string, err error) {
			return got, store.SQL().QueryRowContext(ctx, ask).Scan(&got)
		},
		"sql transaction": func(ctx context.Context) (got string, err error) {
			tx, err := store.SQL().BeginTx(ctx, nil)
			if err != nil {
				return "", err
			}
			defer func() { _ = tx.Rollback() }()
			return got, tx.QueryRowContext(ctx, ask).Scan(&got)
		},
		"transaction": func(ctx context.Context) (got string, err error) {
			err = store.InTx(ctx, func(ctx context.Context, tx *Tx) error { return tx.QueryRow(ctx, ask).Scan(&got) })
			return got, err
		},
		"snapshot": func(ctx context.Context) (got string, err error) {
			err = store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *Tx) error { return tx.QueryRow(ctx, ask).Scan(&got) })
			return got, err
		},
	}
	person := t.Context()
	token := WithCredential(person, "usr_o'brien", "tok_1")
	for name, way := range ways {
		for round := range 2 {
			if got, err := way(token); err != nil || got != "usr_o'brien tok_1" {
				t.Errorf("%s %d, with a token: %q %v", name, round, got, err)
			}
			if got, err := way(person); err != nil || got != "" {
				t.Errorf("%s %d, the next user of the connection is %q %v", name, round, got, err)
			}
		}
	}
	// A failed statement gives its connection back clean, and a written row is kept.
	for name, exec := range map[string]func(context.Context, string) error{
		"pool": func(ctx context.Context, q string) error { _, err := store.Pool().Exec(ctx, q); return err },
		"sql":  func(ctx context.Context, q string) error { _, err := store.SQL().ExecContext(ctx, q); return err },
	} {
		if exec(token, `SELECT 1/0`) == nil {
			t.Errorf("%s: a failed statement answers no error", name)
		}
		table := "credential_kept_" + name
		if err := exec(token, `CREATE TABLE `+table+`(x int)`); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := exec(person, `DROP TABLE `+table); err != nil {
			t.Errorf("%s: a statement of a token was not committed: %v", name, err)
		}
		if got, err := ways["pool row"](person); err != nil || got != "" {
			t.Errorf("%s, after a failure: %q %v", name, got, err)
		}
	}
}
