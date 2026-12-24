package installation

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestASettingKeepsItsLastValueOnPostgres(t *testing.T) {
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
	read := func(want string) {
		t.Helper()
		if got, err := Setting(ctx, store, name, "off"); err != nil || got != want {
			t.Fatalf("setting=%q err=%v, want %q", got, err, want)
		}
	}
	read("off")
	for _, value := range []string{"list", "everyone"} {
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return SetTx(ctx, tx, name, value, "operator_1") }); err != nil {
			t.Fatal(err)
		}
		read(value)
	}
	if _, err := Setting(ctx, store, name, 0); err == nil {
		t.Fatal("a text was read as a number")
	}
}
