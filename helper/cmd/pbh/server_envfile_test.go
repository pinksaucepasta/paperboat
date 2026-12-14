package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

func TestServerEnvFileIsNormalizedAndRefusesWhatPbhMustNeverPass(t *testing.T) {
	got, err := parseServerEnvFile("# the domains\nPAPERBOAT_TUNNEL_BASE_DOMAIN = \"t.example.test\"\n\nPAPERBOAT_PREVIEW_BASE_DOMAIN=p.example.test\nPAPERBOAT_DOMAIN='example.test'\r\n")
	want := "PAPERBOAT_DOMAIN=example.test\nPAPERBOAT_PREVIEW_BASE_DOMAIN=p.example.test\nPAPERBOAT_TUNNEL_BASE_DOMAIN=t.example.test\n"
	if err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, err)
	}
	for name, text := range map[string]string{
		"secret file path":  "PAPERBOAT_WORKOS_API_KEY_FILE=/x",
		"secret value":      "PAPERBOAT_STRIPE_API_KEY=sk_live_x",
		"billing":           "PAPERBOAT_BILLING_STRIPE_TAX=true",
		"database":          "PAPERBOAT_DATABASE_DSN=postgres://u:p@h/d",
		"pbh owned":         "PAPERBOAT_STATE_DIRECTORY=/tmp",
		"environment":       "PAPERBOAT_ENV=development",
		"private ingress":   "PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS=true",
		"unknown":           "PAPERBOAT_TYPO=1",
		"not a setting":     "PATH=/bin",
		"no value":          "PAPERBOAT_DOMAIN",
		"lowercase":         "paperboat_domain=x",
		"duplicate":         "PAPERBOAT_DOMAIN=a\nPAPERBOAT_DOMAIN=b",
		"control character": "PAPERBOAT_DOMAIN=a\x00b",
		"escape character":  "PAPERBOAT_MAIL_SITE_URL=a\x1bb",
	} {
		if _, err := parseServerEnvFile(text); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestServerInstallStoresReplacesAndRemovesTheEnvFile(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	file := writeInput(t, "env", "PAPERBOAT_RUNTIME_BASE_DOMAIN=run.example.test")
	if err := run(context.Background(), serverInstallArgs(t, dir, "--env-file", file), io.Discard); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(containers.ServerEnvFile(dir))
	if err != nil || string(stored) != "PAPERBOAT_RUNTIME_BASE_DOMAIN=run.example.test\n" {
		t.Fatalf("stored %q %v", stored, err)
	}
	if info, _ := os.Stat(containers.ServerEnvFile(dir)); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	rerun := func(extra ...string) error {
		return run(context.Background(), append([]string{"install", "--no-service", "--state-dir", dir, "--server-image", "example.test/server:2", "--proxy-image", "caddy:2"}, extra...), io.Discard)
	}
	if err := rerun(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(containers.ServerEnvFile(dir)); err != nil {
		t.Fatal("a rerun without the flag removed the settings")
	}
	if err := rerun("--env-file", writeInput(t, "env2", "PAPERBOAT_CERTIFICATES_ISSUER=pebble")); err != nil {
		t.Fatal(err)
	}
	if stored, _ := os.ReadFile(containers.ServerEnvFile(dir)); string(stored) != "PAPERBOAT_CERTIFICATES_ISSUER=pebble\n" {
		t.Fatalf("not replaced: %q", stored)
	}
	if err := rerun("--env-file", writeInput(t, "bad", "PAPERBOAT_STRIPE_API_KEY=x")); err == nil || !strings.Contains(err.Error(), "billing") && !strings.Contains(err.Error(), "secret") {
		t.Fatalf("a Stripe key accepted: %v", err)
	}
	if err := rerun("--remove-env-file"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(containers.ServerEnvFile(dir)); !os.IsNotExist(err) {
		t.Fatal("not removed")
	}
}
