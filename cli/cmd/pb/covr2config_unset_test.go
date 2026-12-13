package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// `pb config unset server` clears only the server URL from the saved config, and any other key is
// refused without touching the file.
func TestCovR2ConfigUnsetServerClearsOnlyServerURL(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	seed := `{"server_url":"https://api.example.test","diagnostics":{"telemetry":"off"},"status_bar":{"theme":"dark"}}`
	if err := os.WriteFile(configPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "unset", "server", "--json")
	if err != nil {
		t.Fatalf("unset server failed: %v\n%s", err, combined)
	}
	data := covR2ConfigData(t, stdout)
	if data["key"] != "server" || data["unset"] != true || data["path"] != configPath {
		t.Fatalf("reported unset = %v, want key server, unset true, path %s", data, configPath)
	}

	saved, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(saved, &raw); err != nil {
		t.Fatalf("saved config is not JSON: %v\n%s", err, saved)
	}
	if _, present := raw["server_url"]; present {
		t.Fatalf("saved config still carries server_url: %s", saved)
	}
	diagnostics, _ := raw["diagnostics"].(map[string]any)
	statusBar, _ := raw["status_bar"].(map[string]any)
	if diagnostics["telemetry"] != "off" || statusBar["theme"] != "dark" {
		t.Fatalf("saved config lost unrelated settings: %s", saved)
	}
	reloaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Diagnostics.Telemetry != "off" || reloaded.StatusBar.Theme != "dark" {
		t.Fatalf("reloaded config = telemetry %q theme %q, want off/dark", reloaded.Diagnostics.Telemetry, reloaded.StatusBar.Theme)
	}

	_, combined, err = covR2ConfigExecute(t, "--config", configPath, "config", "unset", "telemetry", "--json")
	if err == nil {
		t.Fatalf("unset telemetry succeeded output:\n%s", combined)
	}
	if !strings.Contains(combined, "usage: pb config unset server") {
		t.Fatalf("refusal = %q, want the unset usage refusal", combined)
	}
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(saved) {
		t.Fatalf("refused unset rewrote the config:\nbefore: %s\nafter:  %s", saved, after)
	}
}
