package operatorbilling

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
)

type (
	Input  = operatoractions.Input
	Result = operatoractions.Result
)

var (
	ErrForbidden = operatoractions.ErrForbidden
	ErrInvalid   = operatoractions.ErrInvalid
	ErrNotFound  = operatoractions.ErrNotFound
	ErrConflict  = operatoractions.ErrConflict
)

// NewService is the core's operator actions with the gifts added, as the server has them.
func NewService(store *db.DB) *operatoractions.Service {
	s := operatoractions.NewService(store)
	Register(s, nil)
	return s
}

func testDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}
