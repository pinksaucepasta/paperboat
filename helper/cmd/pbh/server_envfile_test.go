package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

// useSettings gives this test its own settings file.
func useSettings(t *testing.T, text string) string {
	t.Helper()
	previous := settingsPath
	settingsPath = filepath.Join(t.TempDir(), "paperboat.env")
	t.Cleanup(func() { settingsPath = previous })
	if err := os.WriteFile(settingsPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return settingsPath
}

func parseTestEnv(text string, extra map[string]string) (envFileChange, error) {
	file, err := settings.Parse(text)
	if err != nil {
		return envFileChange{}, err
	}
	return serverSettings(file, extra, "/state/server/secrets")
}

const required = "PAPERBOAT_DOMAIN=example.test\nPAPERBOAT_OPERATOR_EMAIL=ops@example.test\n"

// The server gets its own part of the file, every secret as a file of its own whether given inline or as NAME_FILE;
// pbh's settings never reach it, and anything neither of them reads is refused with its line.
func TestTheServersPartOfTheSettingsFile(t *testing.T) {
	dir := t.TempDir()
	file := func(name, value string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ring, huge, binary := file("ring", "current:a\nold:b\n"), file("huge", strings.Repeat("k", 65<<10)), file("binary", "a\x00b")
	got, err := parseTestEnv("# the domains\nPAPERBOAT_PARTS=server\nPAPERBOAT_DNS_API_TOKEN=dns-secret\nPAPERBOAT_TUNNEL_BASE_DOMAIN = \"t.example.test\"\n\n"+
		"PAPERBOAT_DOMAIN='example.test'\r\nPAPERBOAT_OPERATOR_EMAIL=ops@example.test\nPAPERBOAT_WORKOS_API_KEY=sk_live_x\nPAPERBOAT_SESSION_KEYS_FILE="+ring+"\n",
		map[string]string{"PAPERBOAT_DATABASE_DSN": "postgres://u:pw@127.0.0.1/pb"})
	if err != nil {
		t.Fatal(err)
	}
	secrets := "/state/server/secrets"
	want := "PAPERBOAT_DATABASE_DSN_FILE=" + secrets + "/database-dsn\nPAPERBOAT_DOMAIN=example.test\nPAPERBOAT_OPERATOR_EMAIL=ops@example.test\n" +
		"PAPERBOAT_SESSION_KEYS_FILE=" + secrets + "/session-keys\nPAPERBOAT_TUNNEL_BASE_DOMAIN=t.example.test\nPAPERBOAT_WORKOS_API_KEY_FILE=" + secrets + "/workos-api-key\n"
	if string(got.content) != want || got.domain != "example.test" || got.email != "ops@example.test" {
		t.Fatalf("got %q", got.content)
	}
	if got.secrets["workos-api-key"] != "sk_live_x" || !strings.HasPrefix(got.secrets["database-dsn"], "postgres://") || got.secrets["session-keys"] != "current:a\nold:b\n" {
		t.Fatalf("secrets %v", got.secrets)
	}
	for name, text := range map[string]string{
		"pbh owned":        "PAPERBOAT_STATE_DIRECTORY=/tmp",
		"environment":      "PAPERBOAT_ENV=development",
		"trusted proxies":  "PAPERBOAT_TRUSTED_PROXY_CIDRS=0.0.0.0/0",
		"sentry switch":    "PAPERBOAT_SENTRY_ENABLED=true",
		"private ingress":  "PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS=true",
		"unknown":          "PAPERBOAT_TYPO=1",
		"unknown file":     "PAPERBOAT_TYPO_FILE=" + ring,
		"plain as file":    "PAPERBOAT_TUNNEL_BASE_DOMAIN_FILE=" + ring,
		"not a setting":    "SHELL=/bin/sh",
		"empty secret":     "PAPERBOAT_WORKOS_API_KEY=",
		"missing file":     "PAPERBOAT_WORKOS_API_KEY_FILE=/does/not/exist",
		"oversized secret": "PAPERBOAT_WORKOS_API_KEY_FILE=" + huge,
		"binary secret":    "PAPERBOAT_WORKOS_API_KEY_FILE=" + binary,
	} {
		if _, err := parseTestEnv(required+text, nil); err == nil || !strings.Contains(err.Error(), "line 3") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parseTestEnv("PAPERBOAT_DOMAIN=example.test\n", nil); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_OPERATOR_EMAIL") {
		t.Errorf("a file without the operator email: %v", err)
	}
}
