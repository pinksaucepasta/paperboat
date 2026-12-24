package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Only a database no server ever used takes the post-deployment migrations before the first server.
func TestAnUnusedDatabaseIsToldFromAUsedOneOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	tx, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, step := range []struct {
		query string
		used  bool
	}{
		// replica: the rows go without their dependents
		{`SET LOCAL session_replication_role=replica; DELETE FROM paperboat.users; DELETE FROM paperboat.installation_edition`, false},
		{`INSERT INTO paperboat.installation_edition(edition) VALUES('core')`, true},
		{`DROP TABLE paperboat.installation_edition`, false}, // before migration 884
		{`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('used','used','used@example.test','active')`, true},
	} {
		if _, err := tx.ExecContext(ctx, step.query); err != nil {
			t.Fatalf("%s: %v", step.query, err)
		}
		if used, err := everUsed(ctx, tx); err != nil || used != step.used {
			t.Fatalf("after %s: used %v, %v", step.query, used, err)
		}
	}
}
