package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// pb config unset puts one key back to its default and leaves the others; an unknown key is refused.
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

	if _, combined, err = covR2ConfigExecute(t, "--config", configPath, "config", "unset", "telemetry", "--json"); err != nil {
		t.Fatalf("unset telemetry failed: %v\n%s", err, combined)
	}
	if reloaded, err = config.Load(configPath); err != nil || reloaded.Diagnostics.Telemetry != "" || reloaded.StatusBar.Theme != "dark" {
		t.Fatalf("after unset telemetry: telemetry %q theme %q err=%v", reloaded.Diagnostics.Telemetry, reloaded.StatusBar.Theme, err)
	}
	_, combined, err = covR2ConfigExecute(t, "--config", configPath, "config", "unset", "theme", "--json")
	if err == nil || !strings.Contains(combined, "the keys are") {
		t.Fatalf("unset of an unknown key: err=%v output=%q", err, combined)
	}
}

// pb config show names every key of set and unset as they do, and marks the lines set elsewhere.
func TestConfigShowUsesSetNames(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	stdout, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "show", "--json")
	if err != nil {
		t.Fatalf("show failed: %v\n%s", err, combined)
	}
	data := covR2ConfigData(t, stdout)
	for _, key := range []string{"server", "telemetry", "agent-skill", "route"} {
		if _, ok := data[key]; !ok {
			t.Errorf("show --json has no %q: %v", key, data)
		}
	}
	if stdout, combined, err = covR2ConfigExecute(t, "--config", configPath, "config", "show"); err != nil {
		t.Fatalf("show failed: %v\n%s", err, combined)
	}
	for _, want := range []string{"server: ", "telemetry: default", "agent-skill: on", "route: default", "(set with pb config status-bar set)"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("show lacks %q:\n%s", want, stdout)
		}
	}
}
