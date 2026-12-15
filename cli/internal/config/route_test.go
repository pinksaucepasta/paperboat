package config

import (
	"path/filepath"
	"testing"
)

// The route a machine persists is what the daemon reads: set, read back, cleared.
func TestRouteSettingFollowsTheConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv(EnvConfigPath, path)
	if got := RouteSetting(); got != "" {
		t.Fatalf("no file: route %q", got)
	}
	for _, route := range []string{"next", ""} {
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Route = route
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
		if got := RouteSetting(); got != route {
			t.Fatalf("saved %q, read %q", route, got)
		}
	}
}
