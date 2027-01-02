package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func TestEachPageGetsItsOwnSettings(t *testing.T) {
	before := defaultDocsURL
	defaultDocsURL = "https://docs.example.test" // the build's own: no setting changes it
	t.Cleanup(func() { defaultDocsURL = before })
	client := filepath.Join(t.TempDir(), "client")
	if err := os.WriteFile(client, []byte("client_1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := settings.Parse("PAPERBOAT_WORKOS_CLIENT_ID_FILE=" + client + `
PAPERBOAT_MAIL_SITE_URL=https://example.test
PAPERBOAT_BACKUP_TO_TYPE=s3
PAPERBOAT_BACKUP_TO_ENDPOINT=s3.example.test
PAPERBOAT_BACKUP_TO_REGION=eu
PAPERBOAT_BACKUP_TO_BUCKET=boat
PAPERBOAT_BACKUP_TO_ACCESS_KEY=key-1
PAPERBOAT_BACKUP_TO_SECRET_KEY=secret-1
PAPERBOAT_STATUS_ADMIN_URL=https://status.example.test
PAPERBOAT_STATUS_ADMIN_TOKEN=token-1
PAPERBOAT_SENTRY_DSN=https://server@tracker.example.test/1
PAPERBOAT_BROWSER_LOGIN_ORIGIN=https://console.example.test, https://other.example.test
PAPERBOAT_ADMIN_ORIGIN=https://panel.example.org
`)
	if err != nil {
		t.Fatal(err)
	}
	trackers, err := pageTrackers(file, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := pageSettings(file, trackers)
	if err != nil {
		t.Fatal(err)
	}
	both := "PAPERBOAT_SITE_URL=https://example.test\nPAPERBOAT_SENTRY_DSN=https://server@tracker.example.test/1\n"
	if got, want := string(pages["console"]), "PAPERBOAT_SELF_HOSTED=true\nPAPERBOAT_DOCS_URL=https://docs.example.test\nWORKOS_CLIENT_ID=client_1\n"+both; got != want {
		t.Errorf("console:\n%s", got)
	}
	if got, want := string(pages["admin"]), "PAPERBOAT_SELF_HOSTED=true\nPAPERBOAT_DOCS_URL=https://docs.example.test\nSTATUS_API_URL=https://status.example.test\nSTATUS_ADMIN_TOKEN=token-1\n"+both; got != want {
		t.Errorf("admin:\n%s", got)
	}
	if got := consoleHost(file); got != "console.example.test" {
		t.Errorf("the console is %q", got)
	}
	if got := adminHost(file); got != "panel.example.org" {
		t.Errorf("the admin panel is %q", got)
	}
	handed := map[string]string{} // what the server gives a machine that runs a page without it
	for _, s := range append(shownSettings(file, containers.ServerSettingNames{Secrets: []string{"PAPERBOAT_WORKOS_CLIENT_ID"}}), shownPageTrackers(trackers)...) {
		if s.Value != "" && slices.Contains(installation.PageSettings, s.Name) {
			handed[s.Name] = s.Value
		}
		if strings.HasSuffix(s.Name, "TOKEN") && (s.Value != "" || !s.Secret) {
			t.Errorf("the admin panel shows %s", s.Name)
		}
		if strings.HasPrefix(s.Name, backupPrefix) && (s.Name != installation.BackupToPrefix+"TYPE" || s.Value != "S3 bucket boat at s3.example.test") {
			t.Errorf("the backup place is shown as %+v", s)
		}
	}
	own, _ := settings.Parse("PAPERBOAT_SERVER_URL=https://api.example.test\nPAPERBOAT_STATUS_ADMIN_TOKEN=token-1\n")
	away, err := pagesFile(own, handed)
	if err != nil {
		t.Fatal(err)
	}
	there, err := pageSettings(away, nil)
	if err != nil || string(there["console"]) != string(pages["console"]) || string(there["admin"]) != string(pages["admin"]) || consoleHost(away) != "console.example.test" || adminHost(away) != "panel.example.org" {
		t.Errorf("on a machine of their own the pages read %s, the console is %q and the admin panel %q (%v)", there, consoleHost(away), adminHost(away), err)
	}
}

func TestPagesOfTheServerThatSellsAreNotSelfHosted(t *testing.T) {
	file, err := settings.Parse("PAPERBOAT_STRIPE_DASHBOARD_URL=https://pay.example.test\n")
	if err != nil {
		t.Fatal(err)
	}
	pages, err := pageSettings(file, nil)
	if err != nil || strings.Contains(string(pages["console"])+string(pages["admin"]), "SELF_HOSTED") {
		t.Fatalf("%s, %v", pages, err)
	}
}
