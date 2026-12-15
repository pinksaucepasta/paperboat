package main

import (
	"errors"
	"strings"
	"testing"
)

func parseTestEnv(text string) (envFileChange, error) {
	files := map[string]string{"/run/dsn": "postgres://u:pw@db.example.test/pb\n", "/run/ring": "current:a\nold:b\n",
		"/run/huge": strings.Repeat("k", 65<<10), "/run/binary": "a\x00b"}
	return parseServerEnvFile(text, "/state/server/secrets", func(path string) ([]byte, error) {
		if v, ok := files[path]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("no such file")
	})
}

const required = "PAPERBOAT_DOMAIN=example.test\nPAPERBOAT_OPERATOR_EMAIL=ops@example.test\n"

// One file in the docker --env-file / systemd EnvironmentFile format: normalized, every secret moved to a file of its
// own whether given inline or as NAME_FILE, and anything the server does not read or pbh sets refused.
func TestServerEnvFileIsNormalizedAndItsSecretsMoveToFiles(t *testing.T) {
	got, err := parseTestEnv("# the domains\nPAPERBOAT_TUNNEL_BASE_DOMAIN = \"t.example.test\"\n\nPAPERBOAT_DOMAIN='example.test'\r\n" +
		"PAPERBOAT_OPERATOR_EMAIL=ops@example.test\nPAPERBOAT_WORKOS_API_KEY=sk_live_x\nPAPERBOAT_DATABASE_DSN_FILE=/run/dsn\nPAPERBOAT_SESSION_KEYS_FILE=/run/ring\n")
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
		"pbh owned":         "PAPERBOAT_STATE_DIRECTORY=/tmp",
		"environment":       "PAPERBOAT_ENV=development",
		"trusted proxies":   "PAPERBOAT_TRUSTED_PROXY_CIDRS=0.0.0.0/0",
		"sentry switch":     "PAPERBOAT_SENTRY_ENABLED=true",
		"private ingress":   "PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS=true",
		"unknown":           "PAPERBOAT_TYPO=1",
		"unknown file":      "PAPERBOAT_TYPO_FILE=/run/dsn",
		"plain as file":     "PAPERBOAT_TUNNEL_BASE_DOMAIN_FILE=/run/dsn",
		"not a setting":     "PATH=/bin",
		"no value":          "PAPERBOAT_MAIL_SITE_URL",
		"lowercase":         "paperboat_mail_site_url=x",
		"duplicate":         "PAPERBOAT_MAIL_SITE_URL=a\nPAPERBOAT_MAIL_SITE_URL=b",
		"secret twice":      "PAPERBOAT_DATABASE_DSN=x\nPAPERBOAT_DATABASE_DSN_FILE=/run/dsn",
		"empty secret":      "PAPERBOAT_WORKOS_API_KEY=",
		"missing file":      "PAPERBOAT_WORKOS_API_KEY_FILE=/run/none",
		"oversized secret":  "PAPERBOAT_WORKOS_API_KEY_FILE=/run/huge",
		"binary secret":     "PAPERBOAT_WORKOS_API_KEY_FILE=/run/binary",
		"control character": "PAPERBOAT_MAIL_SITE_URL=a\x00b",
		"escape character":  "PAPERBOAT_MAIL_SITE_URL=a\x1bb",
	} {
		if _, err := parseTestEnv(required + text); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := parseTestEnv("PAPERBOAT_DOMAIN=example.test\n"); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_OPERATOR_EMAIL") {
		t.Errorf("a file without the operator email: %v", err)
	}
}
