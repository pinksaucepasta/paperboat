package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

func writeInput(t *testing.T, name, value string) string {
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// serverEnvText is a complete settings file: secrets inline and as NAME_FILE.
func serverEnvText(t *testing.T, extra ...string) string {
	return strings.Join(append([]string{"# my server", "PAPERBOAT_PARTS=server", "PAPERBOAT_DOMAIN=pb.example.test", "PAPERBOAT_OPERATOR_EMAIL=ops@example.test",
		"PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare", "PAPERBOAT_CONSOLE_CLIENT_IP_KEY=ip-key-1", "PAPERBOAT_WORKOS_CLIENT_ID=client_123",
		"PAPERBOAT_WORKOS_API_KEY_FILE=" + writeInput(t, "workos", "sk_test_1"), "PAPERBOAT_CERTIFICATES_DNS_SETTINGS_FILE=" + writeInput(t, "dns", `{"api_token":"cf_token_1"}`),
		"PAPERBOAT_DATABASE_DSN_FILE=" + writeInput(t, "dsn", testDatabaseURL)}, extra...), "\n") + "\n"
}

// applyIn runs pbh apply on an isolated state directory, without the service.
func applyIn(dir string, extra ...string) error {
	return run(context.Background(), append([]string{"apply", "--no-service", "--state-dir", dir, "--server-image", "example.test/server:1" + testDigest, "--proxy-image", "caddy:2" + testDigest}, extra...), io.Discard)
}

const testDatabaseURL = "postgres://paperboat:pw@db.example.test:5432/paperboat?sslmode=verify-full"

func secretValue(t *testing.T, dir, name string) string {
	value, err := containers.ReadServerSecret(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func stateDir(t *testing.T) string {
	t.Helper()
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	return filepath.Join(t.TempDir(), "state")
}

func TestApplyKeepsSecretsOutOfWhatTheContainerIsStartedWith(t *testing.T) {
	dir := stateDir(t)
	useSettings(t, serverEnvText(t))
	if err := applyIn(dir); err != nil {
		t.Fatal(err)
	}
	c, err := containers.LoadServerConfig(dir)
	if err != nil || c.Domain != "pb.example.test" || c.Images.Server != "example.test/server:1"+testDigest {
		t.Fatalf("config %+v %v", c, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, containers.ServerConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(containers.ServerEnvFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk_test_1", "cf_token_1", "pw@db", "ip-key-1", "client_123"} {
		if strings.Contains(string(raw), secret) || strings.Contains(string(env), secret) {
			t.Fatalf("secret %q in server.json or the container's settings", secret)
		}
	}
	if secretValue(t, dir, "workos-api-key") != "sk_test_1" || secretValue(t, dir, "workos-client-id") != "client_123" || secretValue(t, dir, "database-dsn") != testDatabaseURL ||
		secretValue(t, dir, "console-client-ip-key") != "ip-key-1" {
		t.Fatal("secrets not stored")
	}
	want := "PAPERBOAT_DATABASE_DSN_FILE=" + filepath.Join(containers.ServerSecretsDir(dir), "database-dsn") + "\n"
	if !strings.Contains(string(env), want) || !strings.Contains(string(env), "PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare\n") || strings.Contains(string(env), "PAPERBOAT_PARTS") {
		t.Fatalf("the container's settings:\n%s", env)
	}
}

func TestApplyFollowsTheFileButNeverToAnotherDomain(t *testing.T) {
	dir := stateDir(t)
	text := serverEnvText(t)
	useSettings(t, text)
	if err := applyIn(dir); err != nil {
		t.Fatal(err)
	}
	// A rotated secret, one that is gone, and another address for the first admin.
	next := strings.Replace(text, "CLIENT_IP_KEY=ip-key-1", "CLIENT_IP_KEY=rotated", 1)
	next = strings.Replace(next, "PAPERBOAT_WORKOS_CLIENT_ID=client_123\n", "", 1)
	useSettings(t, strings.Replace(next, "ops@example.test", "else@example.test", 1))
	if err := applyIn(dir, "--server-image", "example.test/server:2"+testDigest); err != nil {
		t.Fatal(err)
	}
	if secretValue(t, dir, "console-client-ip-key") != "rotated" || secretValue(t, dir, "workos-client-id") != "" || secretValue(t, dir, "database-dsn") != testDatabaseURL {
		t.Fatal("the secrets do not follow the settings file")
	}
	if c, err := containers.LoadServerConfig(dir); err != nil || c.Images.Server != "example.test/server:2"+testDigest || c.Email != "else@example.test" {
		t.Fatalf("after the change %+v %v", c, err)
	}
	useSettings(t, strings.Replace(text, "pb.example.test", "other.example.test", 1))
	if err := applyIn(dir); err == nil || !strings.Contains(err.Error(), "cannot change") {
		t.Fatalf("another domain: %v", err)
	}
	useSettings(t, text+"PAPERBOAT_PUBLIC_BASE_URL=https://api.other.example.test\n")
	if err := applyIn(dir); err == nil || !strings.Contains(err.Error(), "the API is at https://api.pb.example.test") {
		t.Fatalf("another address of the API: %v", err)
	}
	if c, _ := containers.LoadServerConfig(dir); c.Domain != "pb.example.test" {
		t.Fatal("a refused apply changed the installation")
	}
}

func TestApplyRefusesAFileItCannotUseAndWritesNothing(t *testing.T) {
	dir := stateDir(t)
	text := serverEnvText(t)
	for name, c := range map[string]struct{ text, want string }{
		"own storage":    {text + "PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET=boat\n", "is set by pbh"},
		"typo":           {text + "PAPERBOAT_TYPO=1\n", "does not know PAPERBOAT_TYPO"},
		"no parts":       {strings.Replace(text, "PAPERBOAT_PARTS=server\n", "", 1), "PAPERBOAT_PARTS is missing"},
		"unknown part":   {strings.Replace(text, "PARTS=server", "PARTS=server,toaster", 1), `"toaster" is not a part`},
		"no domain":      {strings.Replace(text, "PAPERBOAT_DOMAIN=pb.example.test\n", "", 1), "PAPERBOAT_DOMAIN is missing"},
		"not a domain":   {strings.Replace(text, "DOMAIN=pb.example.test", "DOMAIN=localhost", 1), "PAPERBOAT_DOMAIN must be"},
		"not an address": {strings.Replace(text, "ops@example.test", "ops", 1), "PAPERBOAT_OPERATOR_EMAIL must be"},
		"one name twice": {text + "PAPERBOAT_STORAGE_HOST=app.pb.example.test\n", "PAPERBOAT_BROWSER_LOGIN_ORIGIN and PAPERBOAT_STORAGE_HOST both give"},
		"not an origin":  {text + "PAPERBOAT_PUBLIC_BASE_URL=http://api.example.test\n", "PAPERBOAT_PUBLIC_BASE_URL must be https://"},
		"given twice":    {text + "PAPERBOAT_DOMAIN=pb.example.test\n", "set twice"},
	} {
		useSettings(t, c.text)
		for _, extra := range [][]string{nil, {"--check"}} {
			if err := applyIn(dir, extra...); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s %v: %v", name, extra, err)
			}
		}
	}
	settingsPath = filepath.Join(t.TempDir(), "none")
	if err := applyIn(dir); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("without a file: %v", err)
	}
	if containers.ServerInstalled(dir) {
		t.Fatal("a refused apply wrote a configuration")
	}
}

func TestApplyCheckChangesNothing(t *testing.T) {
	dir := stateDir(t)
	useSettings(t, serverEnvText(t))
	if err := applyIn(dir, "--check"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("pbh apply --check made the state directory: %v", err)
	}
}

func TestInstallOnAServerMachineNamesApply(t *testing.T) {
	dir := stateDir(t)
	useSettings(t, serverEnvText(t))
	if err := applyIn(dir); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"install", "--no-service", "--state-dir", dir}, io.Discard); err == nil || !strings.Contains(err.Error(), "pbh apply") {
		t.Errorf("install: %v", err)
	}
}

// The database pbh runs is installed only when something is set up, and never beside another one the file names.
func TestTheDatabaseOnThisMachine(t *testing.T) {
	made := 0
	before := installDatabase
	installDatabase = func(context.Context, io.Writer) (string, error) { made++; return "postgres://made", nil }
	t.Cleanup(func() { installDatabase = before })
	dir := t.TempDir()
	file, err := settings.Parse("PAPERBOAT_PARTS=server,database\n")
	if err != nil {
		t.Fatal(err)
	}
	if dsn, err := databaseHere(t.Context(), dir, file, nil, false, io.Discard); err != nil || dsn != "" || made != 0 {
		t.Fatalf("a check: %q %v, installed %d times", dsn, err, made)
	}
	if dsn, err := databaseHere(t.Context(), dir, file, nil, true, io.Discard); err != nil || dsn != "postgres://made" || made != 1 {
		t.Fatalf("%q %v, installed %d times", dsn, err, made)
	}
	if err := file.Set(databaseSetting, "postgres://other"); err != nil {
		t.Fatal(err)
	}
	if _, err := databaseHere(t.Context(), dir, file, nil, true, io.Discard); err == nil || made != 1 {
		t.Fatalf("two databases: %v, installed %d times", err, made)
	}
}

func TestTheServerGetsTheDNSKeyAsOneSecret(t *testing.T) {
	parse := func(text string) *settings.File {
		file, err := settings.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	extra := map[string]string{}
	if err := addDNS(parse("PAPERBOAT_DNS_PROVIDER=cloudflare\nPAPERBOAT_DNS_API_TOKEN=t\"1\n"), extra); err != nil {
		t.Fatal(err)
	}
	if extra["PAPERBOAT_CERTIFICATES_DNS_PROVIDER"] != "cloudflare" || extra["PAPERBOAT_CERTIFICATES_DNS_SETTINGS"] != `{"api_token":"t\"1"}` {
		t.Fatalf("got %v", extra)
	}
	for text, want := range map[string]string{
		"PAPERBOAT_DNS_PROVIDER=nobody\n":                                                       "nobody",
		"PAPERBOAT_DNS_PROVIDER=cloudflare\n":                                                   "PAPERBOAT_DNS_API_TOKEN is missing",
		"PAPERBOAT_DNS_PROVIDER=cloudflare\nPAPERBOAT_DNS_API_TOKEN=t\nPAPERBOAT_DNS_TOKNE=x\n": "PAPERBOAT_DNS_TOKNE",
	} {
		if err := addDNS(parse(text), map[string]string{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
	// An image that does not know the name never gets the key as a plain setting.
	file := parse("PAPERBOAT_DOMAIN=pb.example.test\nPAPERBOAT_OPERATOR_EMAIL=ops@example.test\n")
	known := containers.ServerSettingNames{Plain: []string{"PAPERBOAT_DOMAIN", "PAPERBOAT_OPERATOR_EMAIL"}, Secrets: []string{"PAPERBOAT_DATABASE_DSN"}}
	if _, err := serverSettings(file, map[string]string{"PAPERBOAT_CERTIFICATES_DNS_SETTINGS": "{}"}, t.TempDir(), known); err == nil {
		t.Fatal("an unknown name was passed on")
	}
}
