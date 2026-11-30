package errorreport

import (
	"os"
	"path/filepath"
	"testing"
)

// Tests never read the developer's real config (its telemetry choice).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "errorreport-config")
	if err != nil {
		panic(err)
	}
	os.Setenv("PAPERBOAT_CONFIG", filepath.Join(dir, "config.json"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
