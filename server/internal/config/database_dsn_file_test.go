package config

import (
	"os"
	"path/filepath"
	"testing"
)

// pbh hands the server its database DSN by file (PAPERBOAT_DATABASE_DSN_FILE): the DSN holds the password, and an env
// value would show in docker inspect.
func TestDatabaseDSNIsReadFromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database-url")
	dsn := "postgres://paperboat:secret@/paperboat?host=/var/lib/paperboat-selfhost/server/pgsocket&sslmode=disable"
	if err := os.WriteFile(path, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Default()
	env := map[string]string{"PAPERBOAT_DATABASE_DSN_FILE": path}
	if err := overlayEnv(&c, func(n string) (string, bool) { v, ok := env[n]; return v, ok }, os.ReadFile); err != nil {
		t.Fatal(err)
	}
	if c.Database.DSN != dsn {
		t.Fatalf("DSN %q", c.Database.DSN)
	}
	env["PAPERBOAT_DATABASE_DSN_FILE"] = filepath.Join(t.TempDir(), "missing")
	if err := overlayEnv(&c, func(n string) (string, bool) { v, ok := env[n]; return v, ok }, os.ReadFile); err == nil {
		t.Fatal("a missing DSN file must fail the load")
	}
}
