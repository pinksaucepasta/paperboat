package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

func TestLoadUsesReleaseServerDefaultWithoutPersistingIt(t *testing.T) {
	previous := buildinfo.DefaultServerURL
	buildinfo.DefaultServerURL = "https://api.release.example"
	t.Cleanup(func() { buildinfo.DefaultServerURL = previous })

	cfg, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerURL != buildinfo.DefaultServerURL {
		t.Fatalf("server URL = %q, want release default %q", cfg.ServerURL, buildinfo.DefaultServerURL)
	}
}

func TestFavoritesEnforceSharedLimitAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := &Config{path: path}
	for index := range MaxFavorites {
		if err := cfg.SetFavorite("machine", fmt.Sprintf("m%d", index), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.SetFavorite("session", "extra", true); !errors.Is(err, ErrFavoriteLimit) {
		t.Fatalf("limit error=%v", err)
	}
	if err := cfg.SetFavorite("machine", "m0", false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetFavorite("session", "s0", true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.IsFavorite("machine", "m0") || !reloaded.IsFavorite("session", "s0") || len(reloaded.Favorites) != MaxFavorites {
		t.Fatalf("favorites=%+v", reloaded.Favorites)
	}
}

func TestNormalizeServerURL(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		valid     bool
	}{
		{"https://api.example/", "https://api.example", true},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080", true},
		{"http://localhost", "http://localhost", true},
		{"http://api.example", "", false},
		{"https://user:pass@api.example", "", false},
		{"https://api.example/path", "", false},
		{"https://api.example?token=x", "", false},
	} {
		got, err := NormalizeServerURL(tc.raw)
		if tc.valid && (err != nil || got != tc.want) {
			t.Fatalf("NormalizeServerURL(%q) = %q, %v", tc.raw, got, err)
		}
		if !tc.valid && err == nil {
			t.Fatalf("NormalizeServerURL(%q) succeeded", tc.raw)
		}
	}
}

func TestSaveUsesRestrictedPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := &Config{path: path, ServerURL: "https://api.example"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !configTestFilePrivate(path, info) {
		t.Fatalf("config file is not private: mode=%o", info.Mode().Perm())
	}
}

func TestLoadPreservesExplicitZeroDialRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"connect":{"dial_retries":0},"server_url":"https://api.example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connect.DialRetries != 0 {
		t.Fatalf("dial retries = %d, want explicit zero", cfg.Connect.DialRetries)
	}
}

func TestLoadAppliesDialRetryDefaultWhenOmitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server_url":"https://api.example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connect.DialRetries != DefaultDialRetries {
		t.Fatalf("dial retries = %d, want %d", cfg.Connect.DialRetries, DefaultDialRetries)
	}
	if cfg.Diagnostics.MaxEventLogBytes != DefaultTelemetryMaxBytes {
		t.Fatalf("telemetry max bytes = %d, want %d", cfg.Diagnostics.MaxEventLogBytes, DefaultTelemetryMaxBytes)
	}
	if cfg.Connect.TerminalOutputQueueChunks != DefaultTerminalOutputQueueChunks ||
		cfg.Connect.TerminalOutputBatchMilliseconds != 0 ||
		cfg.Connect.TerminalOutputBufferBytes != DefaultTerminalOutputBufferBytes {
		t.Fatalf("terminal output defaults = %+v", cfg.Connect)
	}
	if got := strings.Join(TerminalEnv, ","); got != "TERM,COLORTERM,TERM_PROGRAM,TERM_PROGRAM_VERSION,LANG,LC_ALL,LC_CTYPE" {
		t.Fatalf("terminal environment = %q", got)
	}
	if cfg.StatusBar.Mode != DefaultStatusBarMode || cfg.StatusBar.Fullscreen != DefaultStatusBarFullscreen || cfg.StatusBar.Theme != DefaultStatusBarTheme || cfg.StatusBar.NoticeSeconds != DefaultStatusBarNoticeSeconds {
		t.Fatalf("status bar defaults = %+v", cfg.StatusBar)
	}
	if got, want := strings.Join(cfg.StatusBar.Left, ","), "computer,terminal"; got != want {
		t.Fatalf("status bar left = %q, want %q", got, want)
	}
	if got, want := strings.Join(cfg.StatusBar.Center, ","), "activity"; got != want {
		t.Fatalf("status bar center = %q, want %q", got, want)
	}
	if got, want := strings.Join(cfg.StatusBar.Right, ","), "connection"; got != want {
		t.Fatalf("status bar right = %q, want %q", got, want)
	}
}

func TestLoadRejectsInvalidTerminalPerformanceConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, raw := range []string{
		`{"connect":{"terminal_output_batch_milliseconds":-1}}`,
		`{"connect":{"input_partial_flush_milliseconds":-1}}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatalf("Load accepted invalid terminal configuration: %s", raw)
		}
	}
}

func TestLoadValidatesStatusBarWidgetsAndPreservesEmptyRegions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"status_bar":{"left":[],"center":["activity"],"right":["connection"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StatusBar.Left == nil || len(cfg.StatusBar.Left) != 0 {
		t.Fatalf("explicit empty left region was replaced: %#v", cfg.StatusBar.Left)
	}
}

// requireDefaultStatusBar checks that a wrong status bar value does not stop Load and is named.
func requireDefaultStatusBar(t *testing.T, path, raw, item string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load stopped on %s: %v", raw, err)
	}
	problem := cfg.StatusBarProblem()
	if problem == nil || !strings.Contains(problem.Error(), path) || !strings.Contains(problem.Error(), item) || !strings.Contains(problem.Error(), "pb config status-bar reset") {
		t.Fatalf("problem for %s = %v", raw, problem)
	}
	if !reflect.DeepEqual(cfg.StatusBar, DefaultStatusBarConfig()) {
		t.Fatalf("status bar in use for %s = %+v", raw, cfg.StatusBar)
	}
}

func TestWrongStatusBarValueIsWarnedOnceAndKeptUntilReset(t *testing.T) {
	var warnings []string
	previous := Warn
	Warn = func(message string) { warnings = append(warnings, message) }
	t.Cleanup(func() { Warn = previous })
	path := filepath.Join(t.TempDir(), "config.json")
	requireDefaultStatusBar(t, path, `{"status_bar":{"left":["unknown"]}}`, `"unknown"`)
	requireDefaultStatusBar(t, path, `{"status_bar":{"left":["computer"],"right":["computer"]}}`, `"computer"`)
	requireDefaultStatusBar(t, path, `{"status_bar":{"mode":"sometimes"}}`, `"sometimes"`)
	if len(warnings) != 1 {
		t.Fatalf("warnings = %q", warnings)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Route = "next"
	if err = cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(path); err != nil || cfg.StatusBarProblem() == nil || cfg.Route != "next" {
		t.Fatalf("another save replaced the file's status bar: %+v %v", cfg, err)
	}
	cfg.SetStatusBar(DefaultStatusBarConfig())
	if err = cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(path); err != nil || cfg.StatusBarProblem() != nil {
		t.Fatalf("reset did not repair: %v %v", cfg.StatusBarProblem(), err)
	}
}

func TestLoadValidatesStatusBarBehaviorAndColors(t *testing.T) {
	for raw, item := range map[string]string{
		`{"status_bar":{"fullscreen":"sometimes"}}`:         "status_bar.fullscreen",
		`{"status_bar":{"theme":"rainbow"}}`:                "status_bar.theme",
		`{"status_bar":{"colors":{"accent":"javascript"}}}`: "status_bar.colors.accent",
		`{"status_bar":{"colors":{"error":"#xyzxyz"}}}`:     "status_bar.colors.error",
	} {
		requireDefaultStatusBar(t, filepath.Join(t.TempDir(), "config.json"), raw, item)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"status_bar":{"fullscreen":"show","theme":"dark","colors":{"accent":"bright_cyan","error":"#ff0033"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("Load rejected valid status bar config: %v", err)
	}
}

func TestSavePreservesExplicitZeroDialRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := &Config{path: path, dialRetriesConfigured: true}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Connect.DialRetries != 0 {
		t.Fatalf("dial retries = %d after save, want explicit zero", reloaded.Connect.DialRetries)
	}
}

func TestTelemetryPathDefaultsBesideConfigAndCanBeDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paperboat", "config.json")
	cfg := &Config{path: path}
	if got, want := cfg.TelemetryPath(), filepath.Join(filepath.Dir(path), "telemetry.jsonl"); got != want {
		t.Fatalf("TelemetryPath() = %q, want %q", got, want)
	}
	cfg.Diagnostics.DisableEventLog = true
	if got := cfg.TelemetryPath(); got != "" {
		t.Fatalf("disabled TelemetryPath() = %q", got)
	}
	cfg.Diagnostics.DisableEventLog = false
	cfg.Diagnostics.EventLogPath = "events/custom.jsonl"
	if got, want := cfg.TelemetryPath(), filepath.Join(filepath.Dir(path), "events", "custom.jsonl"); got != want {
		t.Fatalf("relative TelemetryPath() = %q, want %q", got, want)
	}
}
