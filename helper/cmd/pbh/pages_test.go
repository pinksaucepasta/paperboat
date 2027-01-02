package main

import (
	"maps"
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
PAPERBOAT_STORAGE_HOST=files.example.net
PAPERBOAT_DOMAIN=boat.example.test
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
	var names containers.ServerConfig
	takeNames(&names, file)
	if names.ConsoleHost() != "console.example.test" || names.AdminHost() != "panel.example.org" || names.FilesHost() != "files.example.net" {
		t.Errorf("the names are %v", names.PartNames())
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
	var namesThere containers.ServerConfig
	takeNames(&namesThere, away)
	there, err := pageSettings(away, nil)
	if err != nil || string(there["console"]) != string(pages["console"]) || string(there["admin"]) != string(pages["admin"]) || !maps.Equal(namesThere.PartNames(), names.PartNames()) {
		t.Errorf("on a machine of their own the pages read %s, the names are %v (%v)", there, namesThere.PartNames(), err)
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

// Every part can have a name under any domain; the others follow the API's domain, or PAPERBOAT_DOMAIN when there is none beside the API.
func TestTheNamesOfTheParts(t *testing.T) {
	const domain = "PAPERBOAT_DOMAIN=boat.example.com\n"
	for text, want := range map[string][]string{ // the API, the console, the admin panel, the file storage, the error tracker
		"": {"api.boat.example.com", "app.boat.example.com", "admin.boat.example.com", "s3.boat.example.com", "errors.boat.example.com"},
		"PAPERBOAT_PUBLIC_BASE_URL=https://rpc.example.org\nPAPERBOAT_STORAGE_HOST=files.example.net\n":  {"rpc.example.org", "app.example.org", "admin.example.org", "files.example.net", "errors.example.org"},
		"PAPERBOAT_PUBLIC_BASE_URL=https://example.org\nPAPERBOAT_ERROR_TRACKER_HOST=bugs.example.net\n": {"example.org", "app.boat.example.com", "admin.boat.example.com", "s3.boat.example.com", "bugs.example.net"},
	} {
		file := parseSettings(t, domain+text)
		var c containers.ServerConfig
		takeNames(&c, file)
		if got := []string{c.APIHost(), c.ConsoleHost(), c.AdminHost(), c.FilesHost(), trackerHost(file)}; !slices.Equal(got, want) {
			t.Errorf("%q: %q", text, got)
		}
		if err := checkPartNames(file, trackerHost(file)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	for text, settings := range map[string][2]string{
		"PAPERBOAT_STORAGE_HOST=app.boat.example.com\n":                                                      {"PAPERBOAT_STORAGE_HOST", "PAPERBOAT_BROWSER_LOGIN_ORIGIN"},
		"PAPERBOAT_PUBLIC_BASE_URL=https://api.tunnel.boat.example.com\n":                                    {"PAPERBOAT_PUBLIC_BASE_URL", "PAPERBOAT_TUNNEL_BASE_DOMAIN"},
		"PAPERBOAT_ADMIN_ORIGIN=https://panel.my.example.net\nPAPERBOAT_TUNNEL_BASE_DOMAIN=my.example.net\n": {"PAPERBOAT_ADMIN_ORIGIN", "PAPERBOAT_TUNNEL_BASE_DOMAIN"},
		"PAPERBOAT_ERROR_TRACKER_HOST=x.runtime.boat.example.com\n":                                          {"PAPERBOAT_ERROR_TRACKER_HOST", "PAPERBOAT_RUNTIME_BASE_DOMAIN"},
	} {
		file := parseSettings(t, domain+text)
		if err := checkPartNames(file, trackerHost(file)); err == nil || !strings.Contains(err.Error(), settings[0]) || !strings.Contains(err.Error(), settings[1]) {
			t.Errorf("%q: %v", text, err)
		}
	}
}
