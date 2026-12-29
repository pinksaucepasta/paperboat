package installation

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// A machine with a page gets what every browser sees anyway, and nothing else of the settings file.
func TestPageSettingsHoldNoSecret(t *testing.T) {
	dir := t.TempDir()
	if out, err := PageSettings(dir); err != nil || len(out.Settings) != 0 {
		t.Fatalf("without a settings file: %v %v", out, err)
	}
	file := `[{"name":"PAPERBOAT_BROWSER_LOGIN_ORIGIN","value":"https://console.example.org","secret":false},{"name":"PAPERBOAT_PAGES_SENTRY_DSN","secret":true},
{"name":"PAPERBOAT_WORKOS_API_KEY","value":"left by mistake","secret":true},{"name":"PAPERBOAT_OPERATOR_EMAIL","value":"ops@example.test","secret":false}]`
	if err := os.WriteFile(filepath.Join(dir, installation.ShownSettingsFile), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := PageSettings(dir); err != nil || !maps.Equal(out.Settings, map[string]string{"PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://console.example.org"}) {
		t.Fatalf("%v %v", out, err)
	}
}
