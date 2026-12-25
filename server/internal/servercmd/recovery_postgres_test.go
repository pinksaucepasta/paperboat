package servercmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// testDatabase is the migrated test database, which the commands under test open too.
func testDatabase(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_DATABASE_DSN", dsn)
	return store
}

func TestTheLockedKeysAndSettingsComeBackOnPostgres(t *testing.T) {
	store := testDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_recovery`); err != nil {
			t.Error(err)
		}
	})
	if _, err := store.Pool().Exec(ctx, `DELETE FROM paperboat.installation_recovery`); err != nil {
		t.Fatal(err)
	}
	if err := runRecovery([]string{"show"}, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "does not hold") {
		t.Fatalf("a database without them: %v", err)
	}
	for _, fill := range []byte{1, 2} { // the second replaces the first
		text := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 300))
		if err := runRecovery([]string{"save"}, strings.NewReader(text+"\n"), &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runRecovery([]string{"show"}, nil, &out); err != nil || strings.TrimSpace(out.String()) != text {
			t.Fatalf("read back %d bytes, err %v", out.Len(), err)
		}
	}
	if err := runRecovery([]string{"save"}, strings.NewReader("not base64!"), &bytes.Buffer{}); err == nil {
		t.Error("text that is not base64 was stored")
	}
}
