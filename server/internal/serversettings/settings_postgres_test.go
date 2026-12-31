package serversettings

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestASettingKeepsItsLastValueAndItsSecretOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	const name = "settings_test"
	remove := func() {
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_settings WHERE name=$1`, name); err != nil {
			t.Error(err)
		}
	}
	remove()
	t.Cleanup(remove)
	store.SetEncryptionKey("test-encryption-key")
	read := func(want, wantSecret string) {
		t.Helper()
		got, sealed, set, err := Get[string](ctx, store.Pool(), name)
		if err != nil || got != want || set != (want != "") || strings.Contains(string(sealed), "hidden") {
			t.Fatalf("setting=%q set=%v err=%v, want %q", got, set, err, want)
		}
		if sealed == nil && wantSecret == "" {
			return
		}
		if secret, err := store.Unseal(sealed); err != nil || string(secret) != wantSecret {
			t.Fatalf("the secret beside %q is not the one stored: %v", want, err)
		}
	}
	in := func(run func(ctx context.Context, tx *db.Tx) error) {
		t.Helper()
		if err := store.InTx(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	read("", "")
	// Without a new secret the stored one stays.
	for _, step := range [][3]string{{"list", "", ""}, {"list", "hidden-1", "hidden-1"}, {"everyone", "", "hidden-1"}, {"everyone", "hidden-2", "hidden-2"}} {
		in(func(ctx context.Context, tx *db.Tx) error {
			return SetTx(ctx, tx, name, step[0], []byte(step[1]), "operator_1")
		})
		read(step[0], step[2])
	}
	if _, _, _, err := Get[int](ctx, store.Pool(), name); err == nil {
		t.Fatal("a text was read as a number")
	}
	in(func(ctx context.Context, tx *db.Tx) error { return RemoveTx(ctx, tx, name) })
	read("", "")
}
