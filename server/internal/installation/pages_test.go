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
	file := `[{"name":"PAPERBOAT_BROWSER_LOGIN_ORIGIN","value":"https://console.example.org","secret":false},{"name":"PAPERBOAT_SENTRY_DSN","secret":true},
{"name":"PAPERBOAT_WORKOS_API_KEY","value":"left by mistake","secret":true},{"name":"PAPERBOAT_OPERATOR_EMAIL","value":"ops@example.test","secret":false}]`
	if err := os.WriteFile(filepath.Join(dir, installation.ShownSettingsFile), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := PageSettings(dir); err != nil || !maps.Equal(out.Settings, map[string]string{"PAPERBOAT_BROWSER_LOGIN_ORIGIN": "https://console.example.org"}) {
		t.Fatalf("%v %v", out, err)
	}
}

// Only the machine the setup is for gets the tracker's keys and its way into the database.
func TestTrackerSetupIsForOneMachine(t *testing.T) {
	dir := t.TempDir()
	if out, err := TrackerSetup(dir, "m1"); out != nil || err != nil {
		t.Fatal(out, err)
	}
	if err := os.WriteFile(filepath.Join(dir, installation.TrackerSetupFile), []byte(`{"machine":"m1","host":"errors.example.test","keys":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := TrackerSetup(dir, "m1"); err != nil || out == nil || out.Host != "errors.example.test" {
		t.Fatal(out, err)
	}
	if out, err := TrackerSetup(dir, "m2"); out != nil || err != nil {
		t.Fatal("another machine got it", err)
	}
}
