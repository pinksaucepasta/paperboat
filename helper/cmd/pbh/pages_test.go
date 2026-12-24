package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

func TestEachPageGetsItsOwnSettings(t *testing.T) {
	client := filepath.Join(t.TempDir(), "client")
	if err := os.WriteFile(client, []byte("client_1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := settings.Parse("PAPERBOAT_WORKOS_CLIENT_ID_FILE=" + client + `
PAPERBOAT_MAIL_SITE_URL=https://example.test
PAPERBOAT_STATUS_URL=https://status.example.test
PAPERBOAT_STATUS_ADMIN_TOKEN=token-1
PAPERBOAT_SENTRY_DSN=https://server@tracker.example.test/1
PAPERBOAT_PAGES_SENTRY_DSN=https://pages@tracker.example.test/2
PAPERBOAT_BROWSER_LOGIN_ORIGIN=https://console.example.test, https://other.example.test
`)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := pageSettings(file)
	if err != nil {
		t.Fatal(err)
	}
	both := "PAPERBOAT_SITE_URL=https://example.test\nPAPERBOAT_SENTRY_DSN=https://pages@tracker.example.test/2\nPAPERBOAT_STATUS_URL=https://status.example.test\n"
	if got, want := string(pages["console"]), "WORKOS_CLIENT_ID=client_1\n"+both; got != want {
		t.Errorf("console:\n%s", got)
	}
	if got, want := string(pages["admin"]), "STATUS_API_URL=https://status.example.test\nSTATUS_ADMIN_TOKEN=token-1\n"+both; got != want {
		t.Errorf("admin:\n%s", got)
	}
	if got := consoleHost(file); got != "console.example.test" {
		t.Errorf("the console is %q", got)
	}
	for _, s := range shownSettings(file, containers.ServerSettingNames{}) {
		if strings.HasSuffix(s.Name, "TOKEN") && (s.Value != "" || !s.Secret) {
			t.Errorf("the admin panel shows %s", s.Name)
		}
	}
}
